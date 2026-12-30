package monitor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/BBZero/op-watch-go/config"
	"github.com/BBZero/op-watch-go/logger"
)

const (
	scriptOutputBufLimit  = 4096
	scriptMsgOutputMaxLen = 500
	scriptWaitDelay       = 2 * time.Second

	scriptEventFailed        = "failed"
	scriptEventAutoRecovered = "auto_recovered"
	scriptEventRecoverFailed = "recover_failed"
	scriptEventRecovered     = "recovered"
	scriptEventCkfail        = "ckfail"
)

type cmdOutcome int

const (
	cmdOutcomeOK cmdOutcome = iota
	cmdOutcomeFail
	cmdOutcomeTimeout
	cmdOutcomeExecErr
	cmdOutcomeCanceled
)

type cmdExecResult struct {
	outcome  cmdOutcome
	exitCode int
	stdout   string
	stderr   string
	reason   string
}

type scriptNotifyEvent struct {
	level   string
	subject string
	title   string
	message string
	rows    [][2]string
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.truncated || b.limit <= 0 {
		return len(p), nil
	}
	remain := b.limit - b.buf.Len()
	if len(p) <= remain {
		b.buf.Write(p)
		return len(p), nil
	}
	if remain > 0 {
		b.buf.Write(p[:remain])
	}
	b.truncated = true
	b.buf.WriteString("\n...(truncated)")
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}

// ScriptMonitor periodically runs a check script and optionally attempts
// automatic recovery before alerting. Each monitor runs in its own goroutine.
type ScriptMonitor struct {
	cfg        config.ScriptMonitConfig
	mailSender *MailSender
	stopCh     <-chan struct{}
	done       chan struct{}
	logtag     string

	checkCount   int
	inFailure    bool
	ckfailActive bool

	// Optional hooks for unit testing.
	execFn   func(args []string, timeout time.Duration) cmdExecResult
	sleepFn  func(d time.Duration) bool
	notifyFn func(event scriptNotifyEvent)
}

func NewScriptMonitor(sc config.ScriptMonitConfig, mailSender *MailSender, stopCh <-chan struct{}) *ScriptMonitor {
	if len(sc.CheckArgs) == 0 && strings.TrimSpace(sc.CheckCmd) != "" {
		if args, err := config.ParseScriptCmd(sc.CheckCmd); err == nil {
			sc.CheckArgs = args
		}
	}
	if len(sc.RecoverArgs) == 0 && strings.TrimSpace(sc.RecoverCmd) != "" {
		if args, err := config.ParseScriptCmd(sc.RecoverCmd); err == nil {
			sc.RecoverArgs = args
		}
	}
	if sc.ScriptPath == "" {
		sc.ScriptPath = config.DefaultScriptPath
	}
	return &ScriptMonitor{
		cfg:        sc,
		mailSender: mailSender,
		stopCh:     stopCh,
		done:       make(chan struct{}),
		logtag:     "[" + scriptMonitTagPrefix + sc.Name + "]",
	}
}

func (m *ScriptMonitor) ThreadName() string { return scriptMonitTagPrefix + m.cfg.Name }

func (m *ScriptMonitor) Start() { go m.run() }

func (m *ScriptMonitor) Join(timeout time.Duration) bool {
	select {
	case <-m.done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (m *ScriptMonitor) isStopping() bool {
	if m.stopCh == nil {
		return false
	}
	select {
	case <-m.stopCh:
		return true
	default:
		return false
	}
}

func (m *ScriptMonitor) run() {
	logger.Infof("%s monitor thread started, script_path=%s, check_cmd=%q, interval=%ds, recheck_delay=%ds, recover_cmd=%q, recover_cnt=%d",
		m.logtag, m.cfg.ScriptPath, m.cfg.CheckCmd, m.cfg.Interval, m.cfg.RecheckDelay, m.cfg.RecoverCmd, m.cfg.RecoverCnt)
	defer func() {
		logger.Infof("%s monitor thread stopped", m.logtag)
		close(m.done)
	}()

	interval := time.Duration(m.cfg.Interval) * time.Second
	for {
		if m.isStopping() {
			return
		}
		m.checkOnce()
		if !m.sleep(interval) {
			return
		}
	}
}

func (m *ScriptMonitor) sleep(d time.Duration) bool {
	if d <= 0 {
		return !m.isStopping()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-m.stopCh:
		return false
	case <-timer.C:
		return true
	}
}

func (m *ScriptMonitor) runSleep(d time.Duration) bool {
	if d <= 0 {
		return !m.isStopping()
	}
	if m.sleepFn != nil {
		return m.sleepFn(d)
	}
	return m.sleep(d)
}

func (m *ScriptMonitor) runExec(args []string, timeout time.Duration) cmdExecResult {
	if m.execFn != nil {
		return m.execFn(args, timeout)
	}
	return m.execScript(args, timeout)
}

func (m *ScriptMonitor) execScript(args []string, timeout time.Duration) cmdExecResult {
	if m.isStopping() {
		return cmdExecResult{outcome: cmdOutcomeCanceled}
	}
	if len(args) == 0 {
		return cmdExecResult{outcome: cmdOutcomeExecErr, reason: "empty command"}
	}

	scriptName := args[0]
	fullPath := filepath.Join(m.cfg.ScriptPath, scriptName)
	info, err := os.Stat(fullPath)
	if err != nil {
		return cmdExecResult{outcome: cmdOutcomeExecErr, reason: err.Error()}
	}
	if !info.Mode().IsRegular() {
		return cmdExecResult{
			outcome: cmdOutcomeExecErr,
			reason:  fmt.Sprintf("script path is not a regular file: %s", fullPath),
		}
	}

	var cmdName string
	var cmdArgs []string
	if strings.HasSuffix(strings.ToLower(scriptName), ".sh") {
		f, err := os.Open(fullPath)
		if err != nil {
			return cmdExecResult{outcome: cmdOutcomeExecErr, reason: err.Error()}
		}
		f.Close()
		cmdName = "bash"
		cmdArgs = append([]string{fullPath}, args[1:]...)
	} else {
		cmdName = fullPath
		cmdArgs = args[1:]
	}

	runCtx, cancelRun := context.WithCancel(context.Background())
	var ctx context.Context
	var cancelTimeout context.CancelFunc
	if timeout > 0 {
		ctx, cancelTimeout = context.WithTimeout(runCtx, timeout)
	} else {
		ctx, cancelTimeout = context.WithCancel(runCtx)
	}
	defer cancelTimeout()

	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		if m.stopCh == nil {
			<-runCtx.Done()
			return
		}
		select {
		case <-m.stopCh:
			cancelRun()
		case <-runCtx.Done():
		}
	}()
	defer func() {
		cancelRun()
		<-watchDone
	}()

	cmd := exec.CommandContext(ctx, cmdName, cmdArgs...)
	cmd.Dir = m.cfg.ScriptPath
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = scriptWaitDelay

	stdout := &limitedBuffer{limit: scriptOutputBufLimit}
	stderr := &limitedBuffer{limit: scriptOutputBufLimit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err = cmd.Run()
	outStr := strings.TrimSpace(stdout.String())
	errStr := strings.TrimSpace(stderr.String())

	if m.isStopping() {
		return cmdExecResult{outcome: cmdOutcomeCanceled, stdout: outStr, stderr: errStr}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return cmdExecResult{
			outcome: cmdOutcomeTimeout,
			stdout:  outStr,
			stderr:  errStr,
			reason:  fmt.Sprintf("timeout after %ds", int(timeout.Seconds())),
		}
	}
	if err == nil || (errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 0) {
		return cmdExecResult{
			outcome:  cmdOutcomeOK,
			exitCode: 0,
			stdout:   outStr,
			stderr:   errStr,
		}
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return cmdExecResult{
			outcome:  cmdOutcomeFail,
			exitCode: exitErr.ExitCode(),
			stdout:   outStr,
			stderr:   errStr,
		}
	}
	return cmdExecResult{
		outcome: cmdOutcomeExecErr,
		stdout:  outStr,
		stderr:  errStr,
		reason:  err.Error(),
	}
}

func (m *ScriptMonitor) checkOnce() {
	defer func() {
		if r := recover(); r != nil {
			logger.Errorf("%s unexpected exception in monitor: %v", m.logtag, r)
		}
	}()
	m.checkCount++

	checkTimeout := time.Duration(m.cfg.CheckTimeout) * time.Second
	checkRes := m.runExec(m.cfg.CheckArgs, checkTimeout)
	if checkRes.outcome == cmdOutcomeCanceled {
		return
	}
	if checkRes.outcome == cmdOutcomeTimeout || checkRes.outcome == cmdOutcomeExecErr {
		m.handleCkfail(checkRes)
		return
	}

	if m.ckfailActive {
		logger.Infof("%s check recovered from ckfail, check_count=%d", m.logtag, m.checkCount)
		m.ckfailActive = false
	}

	if checkRes.outcome == cmdOutcomeOK {
		if m.inFailure {
			m.inFailure = false
			logger.Infof("%s check recovered, check_count=%d", m.logtag, m.checkCount)
			m.notifyRecovered()
		} else if m.checkCount <= 10 || m.checkCount%100 == 0 {
			logger.Infof("%s check res: ok, check_count=%d", m.logtag, m.checkCount)
		}
		return
	}

	// checkRes.outcome == cmdOutcomeFail
	if m.inFailure {
		if m.checkCount <= 10 || m.checkCount%100 == 0 {
			logger.Warnf("%s check still failing (alert already sent), exit_code=%d, check_count=%d",
				m.logtag, checkRes.exitCode, m.checkCount)
		}
		return
	}

	if m.cfg.RecheckDelay > 0 {
		logger.Warnf("%s check failed (exit=%d), will recheck in %ds, check_count=%d",
			m.logtag, checkRes.exitCode, m.cfg.RecheckDelay, m.checkCount)
		if !m.runSleep(time.Duration(m.cfg.RecheckDelay) * time.Second) {
			return
		}
		recheckRes := m.runExec(m.cfg.CheckArgs, checkTimeout)
		switch recheckRes.outcome {
		case cmdOutcomeCanceled:
			return
		case cmdOutcomeTimeout, cmdOutcomeExecErr:
			m.handleCkfail(recheckRes)
			return
		case cmdOutcomeOK:
			logger.Infof("%s recheck ok (transient failure ignored), check_count=%d", m.logtag, m.checkCount)
			return
		case cmdOutcomeFail:
			checkRes = recheckRes
		}
	}

	if len(m.cfg.RecoverArgs) == 0 || m.cfg.RecoverCnt <= 0 {
		m.inFailure = true
		logger.Errorf("%s check failed (no recover configured), exit_code=%d, check_count=%d",
			m.logtag, checkRes.exitCode, m.checkCount)
		m.notifyCheckFailed(checkRes)
		return
	}

	recoverTimeout := time.Duration(m.cfg.RecoverTimeout) * time.Second
	recoverDelay := time.Duration(m.cfg.RecoverDelay) * time.Second
	var lastRecRes cmdExecResult
	var lastAttempt int
	var lastReason string

	for attempt := 1; attempt <= m.cfg.RecoverCnt; attempt++ {
		lastAttempt = attempt
		recRes := m.runExec(m.cfg.RecoverArgs, recoverTimeout)
		lastRecRes = recRes

		switch recRes.outcome {
		case cmdOutcomeCanceled:
			return
		case cmdOutcomeExecErr:
			lastReason = recRes.reason
			m.inFailure = true
			logger.Errorf("%s recover exec error on attempt %d/%d: %s, check_count=%d",
				m.logtag, attempt, m.cfg.RecoverCnt, lastReason, m.checkCount)
			m.notifyRecoverFailed(attempt, m.cfg.RecoverCnt, checkRes, recRes, lastReason)
			return
		case cmdOutcomeTimeout, cmdOutcomeFail:
			if recRes.outcome == cmdOutcomeTimeout {
				lastReason = recRes.reason
			} else {
				lastReason = fmt.Sprintf("exit %d", recRes.exitCode)
			}
			logger.Warnf("%s recover attempt %d/%d failed (%s), check_count=%d",
				m.logtag, attempt, m.cfg.RecoverCnt, lastReason, m.checkCount)
			if attempt < m.cfg.RecoverCnt && recoverDelay > 0 {
				if !m.runSleep(recoverDelay) {
					return
				}
			}
		case cmdOutcomeOK:
			logger.Infof("%s recover attempt %d/%d exited 0, waiting %ds before verify, check_count=%d",
				m.logtag, attempt, m.cfg.RecoverCnt, m.cfg.RecoverDelay, m.checkCount)
			if recoverDelay > 0 {
				if !m.runSleep(recoverDelay) {
					return
				}
			}
			verifyRes := m.runExec(m.cfg.CheckArgs, checkTimeout)
			switch verifyRes.outcome {
			case cmdOutcomeCanceled:
				return
			case cmdOutcomeTimeout, cmdOutcomeExecErr:
				m.handleCkfail(verifyRes)
				return
			case cmdOutcomeOK:
				logger.Warnf("%s auto recovered on attempt %d/%d, check_count=%d",
					m.logtag, attempt, m.cfg.RecoverCnt, m.checkCount)
				m.notifyAutoRecovered(attempt, m.cfg.RecoverCnt, checkRes, recRes)
				return
			case cmdOutcomeFail:
				lastReason = fmt.Sprintf("exited 0 but verify failed (exit %d)", verifyRes.exitCode)
				logger.Warnf("%s recover attempt %d/%d %s, check_count=%d",
					m.logtag, attempt, m.cfg.RecoverCnt, lastReason, m.checkCount)
				checkRes = verifyRes
			}
		}
	}

	m.inFailure = true
	logger.Errorf("%s auto recover failed after %d/%d attempts (%s), check_count=%d",
		m.logtag, lastAttempt, m.cfg.RecoverCnt, lastReason, m.checkCount)
	m.notifyRecoverFailed(lastAttempt, m.cfg.RecoverCnt, checkRes, lastRecRes, lastReason)
}

func (m *ScriptMonitor) handleCkfail(res cmdExecResult) {
	reason := res.reason
	if reason == "" {
		reason = "unknown check failure"
	}
	if m.ckfailActive {
		if m.checkCount <= 10 || m.checkCount%100 == 0 {
			logger.Warnf("%s ckfail persists: %s, check_count=%d", m.logtag, reason, m.checkCount)
		}
		return
	}
	m.ckfailActive = true
	logger.Errorf("%s check failed (ckfail): %s, check_count=%d", m.logtag, reason, m.checkCount)
	m.notifyCkfail(reason, res)
}

func (m *ScriptMonitor) emitNotify(event scriptNotifyEvent) {
	if m.notifyFn != nil {
		m.notifyFn(event)
		return
	}
	if m.mailSender == nil {
		return
	}
	m.mailSender.sendNormalNoti(
		event.level,
		event.subject,
		event.title,
		event.message,
		flagPrefix+"script-"+strconv.Itoa(m.checkCount),
		m.logtag,
		event.rows,
	)
}

func (m *ScriptMonitor) notifyCheckFailed(checkRes cmdExecResult) {
	title := fmt.Sprintf("腳本監控異常: %s", m.cfg.Name)
	msg := fmt.Sprintf("check_cmd %q failed with exit code %d.", m.cfg.CheckCmd, checkRes.exitCode)
	if out := formatCmdOutput(checkRes); out != "" {
		msg += "\n" + out
	}
	m.emitNotify(scriptNotifyEvent{
		level:   notiLevelError,
		subject: title,
		title:   title,
		message: msg,
		rows: [][2]string{
			{"監控名稱", sanitizeRowValue(m.cfg.Name)},
			{"狀態", scriptEventFailed},
			{"Check ExitCode", strconv.Itoa(checkRes.exitCode)},
			{"累計檢測次數", strconv.Itoa(m.checkCount)},
		},
	})
}

func (m *ScriptMonitor) notifyAutoRecovered(attempt, maxAttempts int, checkRes, recRes cmdExecResult) {
	title := fmt.Sprintf("腳本監控異常已自動恢復: %s", m.cfg.Name)
	msg := fmt.Sprintf("check_cmd %q failed (exit %d), recovered by %q on attempt %d/%d.",
		m.cfg.CheckCmd, checkRes.exitCode, m.cfg.RecoverCmd, attempt, maxAttempts)
	if out := formatCmdOutput(checkRes); out != "" {
		msg += "\n[Check Output]\n" + out
	}
	if out := formatCmdOutput(recRes); out != "" {
		msg += "\n[Recover Output]\n" + out
	}
	m.emitNotify(scriptNotifyEvent{
		level:   notiLevelWarning,
		subject: title,
		title:   title,
		message: msg,
		rows: [][2]string{
			{"監控名稱", sanitizeRowValue(m.cfg.Name)},
			{"狀態", scriptEventAutoRecovered},
			{"Check ExitCode", strconv.Itoa(checkRes.exitCode)},
			{"恢復嘗試次數", fmt.Sprintf("%d/%d", attempt, maxAttempts)},
			{"累計檢測次數", strconv.Itoa(m.checkCount)},
		},
	})
}

func (m *ScriptMonitor) notifyRecoverFailed(attempt, maxAttempts int, checkRes, recRes cmdExecResult, reason string) {
	title := fmt.Sprintf("腳本監控自動恢復失敗: %s", m.cfg.Name)
	msg := fmt.Sprintf("check_cmd %q failed (exit %d); recover_cmd %q failed after %d/%d attempts (%s).",
		m.cfg.CheckCmd, checkRes.exitCode, m.cfg.RecoverCmd, attempt, maxAttempts, reason)
	if out := formatCmdOutput(checkRes); out != "" {
		msg += "\n[Check Output]\n" + out
	}
	if out := formatCmdOutput(recRes); out != "" {
		msg += "\n[Recover Output]\n" + out
	}
	m.emitNotify(scriptNotifyEvent{
		level:   notiLevelError,
		subject: title,
		title:   title,
		message: msg,
		rows: [][2]string{
			{"監控名稱", sanitizeRowValue(m.cfg.Name)},
			{"狀態", scriptEventRecoverFailed},
			{"Check ExitCode", strconv.Itoa(checkRes.exitCode)},
			{"Recover 結果", sanitizeRowValue(reason)},
			{"恢復嘗試次數", fmt.Sprintf("%d/%d", attempt, maxAttempts)},
			{"累計檢測次數", strconv.Itoa(m.checkCount)},
		},
	})
}

func (m *ScriptMonitor) notifyRecovered() {
	title := fmt.Sprintf("腳本監控恢復正常: %s", m.cfg.Name)
	msg := fmt.Sprintf("check_cmd %q returned exit code 0.", m.cfg.CheckCmd)
	m.emitNotify(scriptNotifyEvent{
		level:   notiLevelInfo,
		subject: title,
		title:   title,
		message: msg,
		rows: [][2]string{
			{"監控名稱", sanitizeRowValue(m.cfg.Name)},
			{"狀態", scriptEventRecovered},
			{"累計檢測次數", strconv.Itoa(m.checkCount)},
		},
	})
}

func (m *ScriptMonitor) notifyCkfail(reason string, res cmdExecResult) {
	title := fmt.Sprintf("腳本監控檢測失敗: %s", m.cfg.Name)
	msg := fmt.Sprintf("check_cmd %q could not complete: %s.", m.cfg.CheckCmd, reason)
	if out := formatCmdOutput(res); out != "" {
		msg += "\n" + out
	}
	m.emitNotify(scriptNotifyEvent{
		level:   notiLevelError,
		subject: title,
		title:   title,
		message: msg,
		rows: [][2]string{
			{"監控名稱", sanitizeRowValue(m.cfg.Name)},
			{"狀態", scriptEventCkfail},
			{"原因", sanitizeRowValue(reason)},
			{"累計檢測次數", strconv.Itoa(m.checkCount)},
		},
	})
}

func sanitizeRowValue(v string) string {
	v = strings.ReplaceAll(v, ",", ";")
	v = strings.ReplaceAll(v, "\r", " ")
	v = strings.ReplaceAll(v, "\n", " ")
	return strings.TrimSpace(v)
}

func formatCmdOutput(res cmdExecResult) string {
	var parts []string
	if res.stdout != "" {
		parts = append(parts, "stdout: "+truncateOutput(res.stdout, scriptMsgOutputMaxLen))
	}
	if res.stderr != "" {
		parts = append(parts, "stderr: "+truncateOutput(res.stderr, scriptMsgOutputMaxLen))
	}
	return strings.Join(parts, "\n")
}

func truncateOutput(s string, maxChars int) string {
	s = strings.TrimSpace(s)
	if maxChars <= 0 || utf8.RuneCountInString(s) <= maxChars {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxChars]) + "..."
}
