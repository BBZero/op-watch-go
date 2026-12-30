package monitor

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/BBZero/op-watch-go/config"
)

func eventRowValue(ev scriptNotifyEvent, key string) string {
	for _, r := range ev.rows {
		if r[0] == key {
			return r[1]
		}
	}
	return ""
}

func TestScriptMonitorStateMachine(t *testing.T) {
	t.Run("steady ok produces no alerts", func(t *testing.T) {
		m := NewScriptMonitor(config.ScriptMonitConfig{
			Name:         "ok-svc",
			ScriptPath:   "/opt/scripts",
			CheckCmd:     "check.sh",
			CheckTimeout: 10,
			Interval:     30,
		}, nil, nil)

		var events []scriptNotifyEvent
		m.notifyFn = func(ev scriptNotifyEvent) { events = append(events, ev) }
		m.execFn = func(args []string, timeout time.Duration) cmdExecResult {
			return cmdExecResult{outcome: cmdOutcomeOK}
		}

		m.checkOnce()
		m.checkOnce()
		if len(events) != 0 {
			t.Fatalf("expected no notifications, got %+v", events)
		}
	})

	t.Run("fail without recover alerts once then suppresses then recovers", func(t *testing.T) {
		m := NewScriptMonitor(config.ScriptMonitConfig{
			Name:         "no-recover",
			ScriptPath:   "/opt/scripts",
			CheckCmd:     "check.sh",
			CheckTimeout: 10,
			Interval:     30,
		}, nil, nil)

		outcomes := []cmdExecResult{
			{outcome: cmdOutcomeFail, exitCode: 2, stderr: "down"},
			{outcome: cmdOutcomeFail, exitCode: 2},
			{outcome: cmdOutcomeOK},
		}
		idx := 0
		var events []scriptNotifyEvent
		m.notifyFn = func(ev scriptNotifyEvent) { events = append(events, ev) }
		m.execFn = func(args []string, timeout time.Duration) cmdExecResult {
			res := outcomes[idx]
			idx++
			return res
		}

		m.checkOnce()
		m.checkOnce()
		m.checkOnce()

		if len(events) != 2 {
			t.Fatalf("expected 2 notifications, got %d: %+v", len(events), events)
		}
		if eventRowValue(events[0], "狀態") != scriptEventFailed || events[0].level != notiLevelError {
			t.Errorf("first event unexpected: %+v", events[0])
		}
		if eventRowValue(events[1], "狀態") != scriptEventRecovered || events[1].level != notiLevelInfo {
			t.Errorf("second event unexpected: %+v", events[1])
		}
	})

	t.Run("transient fail cleared by recheck skips recover and alert", func(t *testing.T) {
		m := NewScriptMonitor(config.ScriptMonitConfig{
			Name:         "recheck-ok",
			ScriptPath:   "/opt/scripts",
			CheckCmd:     "check.sh",
			CheckTimeout: 10,
			RecheckDelay: 5,
			RecoverCmd:   "recover.sh",
			RecoverCnt:   2,
			Interval:     30,
		}, nil, nil)

		var sleeps []time.Duration
		var calls []string
		var events []scriptNotifyEvent
		m.sleepFn = func(d time.Duration) bool {
			sleeps = append(sleeps, d)
			return true
		}
		m.notifyFn = func(ev scriptNotifyEvent) { events = append(events, ev) }
		callNum := 0
		m.execFn = func(args []string, timeout time.Duration) cmdExecResult {
			calls = append(calls, args[0])
			callNum++
			if callNum == 1 {
				return cmdExecResult{outcome: cmdOutcomeFail, exitCode: 1}
			}
			return cmdExecResult{outcome: cmdOutcomeOK}
		}

		m.checkOnce()
		if !reflect.DeepEqual(calls, []string{"check.sh", "check.sh"}) {
			t.Errorf("calls = %v", calls)
		}
		if !reflect.DeepEqual(sleeps, []time.Duration{5 * time.Second}) {
			t.Errorf("sleeps = %v", sleeps)
		}
		if len(events) != 0 || m.inFailure {
			t.Errorf("unexpected events=%+v inFailure=%v", events, m.inFailure)
		}
	})

	t.Run("recheck ckfail triggers ckfail without recover", func(t *testing.T) {
		m := NewScriptMonitor(config.ScriptMonitConfig{
			Name:         "recheck-ckfail",
			ScriptPath:   "/opt/scripts",
			CheckCmd:     "check.sh",
			CheckTimeout: 10,
			RecheckDelay: 5,
			RecoverCmd:   "recover.sh",
			RecoverCnt:   2,
			Interval:     30,
		}, nil, nil)

		var calls []string
		var events []scriptNotifyEvent
		m.sleepFn = func(d time.Duration) bool { return true }
		m.notifyFn = func(ev scriptNotifyEvent) { events = append(events, ev) }
		callNum := 0
		m.execFn = func(args []string, timeout time.Duration) cmdExecResult {
			calls = append(calls, args[0])
			callNum++
			if callNum == 1 {
				return cmdExecResult{outcome: cmdOutcomeFail, exitCode: 1}
			}
			return cmdExecResult{outcome: cmdOutcomeTimeout, reason: "timeout after 10s"}
		}

		m.checkOnce()
		if !reflect.DeepEqual(calls, []string{"check.sh", "check.sh"}) {
			t.Errorf("calls = %v", calls)
		}
		if len(events) != 1 || eventRowValue(events[0], "狀態") != scriptEventCkfail {
			t.Errorf("events = %+v", events)
		}
		if !m.ckfailActive || m.inFailure {
			t.Errorf("ckfailActive=%v inFailure=%v", m.ckfailActive, m.inFailure)
		}
	})

	t.Run("ckfail deduplicated, never recovers, and preserves inFailure", func(t *testing.T) {
		m := NewScriptMonitor(config.ScriptMonitConfig{
			Name:         "ckfail-preserve",
			ScriptPath:   "/opt/scripts",
			CheckCmd:     "check.sh",
			CheckTimeout: 10,
			RecoverCmd:   "recover.sh",
			RecoverCnt:   2,
			Interval:     30,
		}, nil, nil)

		seq := []cmdExecResult{
			{outcome: cmdOutcomeFail, exitCode: 1},                              // checkOnce 1: check fail
			{outcome: cmdOutcomeFail, exitCode: 1},                              // checkOnce 1: recover 1 fail
			{outcome: cmdOutcomeFail, exitCode: 1},                              // checkOnce 1: recover 2 fail -> inFailure=true
			{outcome: cmdOutcomeTimeout, reason: "timeout after 10s"},           // checkOnce 2: ckfail -> notify ckfail
			{outcome: cmdOutcomeExecErr, reason: "no such file or directory"},   // checkOnce 3: ckfail -> suppressed
			{outcome: cmdOutcomeOK},                                             // checkOnce 4: ok -> clears ckfail & notifies recovered
		}
		idx := 0
		var events []scriptNotifyEvent
		m.sleepFn = func(d time.Duration) bool { return true }
		m.notifyFn = func(ev scriptNotifyEvent) { events = append(events, ev) }
		m.execFn = func(args []string, timeout time.Duration) cmdExecResult {
			res := seq[idx]
			idx++
			return res
		}

		m.checkOnce()
		if !m.inFailure {
			t.Fatalf("expected inFailure=true after recover failure")
		}
		m.checkOnce()
		m.checkOnce()
		if !m.inFailure || !m.ckfailActive {
			t.Fatalf("expected inFailure=true ckfailActive=true, got %v %v", m.inFailure, m.ckfailActive)
		}
		m.checkOnce()
		if m.inFailure || m.ckfailActive {
			t.Fatalf("expected inFailure=false ckfailActive=false, got %v %v", m.inFailure, m.ckfailActive)
		}

		if len(events) != 3 {
			t.Fatalf("expected 3 events (recover_failed, ckfail, recovered), got %d: %+v", len(events), events)
		}
		if eventRowValue(events[0], "狀態") != scriptEventRecoverFailed ||
			eventRowValue(events[1], "狀態") != scriptEventCkfail ||
			eventRowValue(events[2], "狀態") != scriptEventRecovered {
			t.Errorf("unexpected event sequence: %+v", events)
		}
	})

	t.Run("auto recover succeeds on first attempt", func(t *testing.T) {
		m := NewScriptMonitor(config.ScriptMonitConfig{
			Name:           "auto-recover-1",
			ScriptPath:     "/opt/scripts",
			CheckCmd:       "check.sh",
			CheckTimeout:   10,
			RecheckDelay:   5,
			RecoverCmd:     "recover.sh",
			RecoverTimeout: 20,
			RecoverDelay:   8,
			RecoverCnt:     3,
			Interval:       30,
		}, nil, nil)

		var calls []string
		var sleeps []time.Duration
		var events []scriptNotifyEvent
		m.sleepFn = func(d time.Duration) bool {
			sleeps = append(sleeps, d)
			return true
		}
		m.notifyFn = func(ev scriptNotifyEvent) { events = append(events, ev) }
		seq := []cmdExecResult{
			{outcome: cmdOutcomeFail, exitCode: 3},
			{outcome: cmdOutcomeFail, exitCode: 3},
			{outcome: cmdOutcomeOK, stdout: "restarted"},
			{outcome: cmdOutcomeOK},
		}
		idx := 0
		m.execFn = func(args []string, timeout time.Duration) cmdExecResult {
			calls = append(calls, args[0])
			res := seq[idx]
			idx++
			return res
		}

		m.checkOnce()
		if !reflect.DeepEqual(calls, []string{"check.sh", "check.sh", "recover.sh", "check.sh"}) {
			t.Errorf("calls = %v", calls)
		}
		if !reflect.DeepEqual(sleeps, []time.Duration{5 * time.Second, 8 * time.Second}) {
			t.Errorf("sleeps = %v", sleeps)
		}
		if len(events) != 1 || events[0].level != notiLevelWarning || eventRowValue(events[0], "狀態") != scriptEventAutoRecovered {
			t.Errorf("events = %+v", events)
		}
		if eventRowValue(events[0], "恢復嘗試次數") != "1/3" {
			t.Errorf("attempt row = %q, want 1/3", eventRowValue(events[0], "恢復嘗試次數"))
		}
		if m.inFailure {
			t.Errorf("expected inFailure=false after auto recovery")
		}
	})

	t.Run("retry after recover fail then succeed", func(t *testing.T) {
		m := NewScriptMonitor(config.ScriptMonitConfig{
			Name:           "retry-recover",
			ScriptPath:     "/opt/scripts",
			CheckCmd:       "check.sh",
			CheckTimeout:   10,
			RecoverCmd:     "recover.sh",
			RecoverTimeout: 20,
			RecoverDelay:   7,
			RecoverCnt:     3,
			Interval:       30,
		}, nil, nil)

		var sleeps []time.Duration
		var events []scriptNotifyEvent
		m.sleepFn = func(d time.Duration) bool {
			sleeps = append(sleeps, d)
			return true
		}
		m.notifyFn = func(ev scriptNotifyEvent) { events = append(events, ev) }
		seq := []cmdExecResult{
			{outcome: cmdOutcomeFail, exitCode: 1}, // initial check fail
			{outcome: cmdOutcomeFail, exitCode: 2}, // recover 1 fail -> sleep 7s
			{outcome: cmdOutcomeOK},                // recover 2 exit 0 -> sleep 7s -> verify
			{outcome: cmdOutcomeOK},                // verify ok
		}
		idx := 0
		m.execFn = func(args []string, timeout time.Duration) cmdExecResult {
			res := seq[idx]
			idx++
			return res
		}

		m.checkOnce()
		if !reflect.DeepEqual(sleeps, []time.Duration{7 * time.Second, 7 * time.Second}) {
			t.Errorf("sleeps = %v", sleeps)
		}
		if len(events) != 1 || eventRowValue(events[0], "恢復嘗試次數") != "2/3" {
			t.Errorf("events = %+v", events)
		}
	})

	t.Run("recover exit 0 but verify fails does not double sleep and exhausts retries", func(t *testing.T) {
		m := NewScriptMonitor(config.ScriptMonitConfig{
			Name:           "verify-fail-no-double-sleep",
			ScriptPath:     "/opt/scripts",
			CheckCmd:       "check.sh",
			CheckTimeout:   10,
			RecoverCmd:     "recover.sh",
			RecoverTimeout: 20,
			RecoverDelay:   6,
			RecoverCnt:     2,
			Interval:       30,
		}, nil, nil)

		var calls []string
		var sleeps []time.Duration
		var events []scriptNotifyEvent
		m.sleepFn = func(d time.Duration) bool {
			sleeps = append(sleeps, d)
			return true
		}
		m.notifyFn = func(ev scriptNotifyEvent) { events = append(events, ev) }
		seq := []cmdExecResult{
			{outcome: cmdOutcomeFail, exitCode: 1}, // initial check fail
			{outcome: cmdOutcomeOK},                // recover 1 exit 0 -> sleep 6s
			{outcome: cmdOutcomeFail, exitCode: 4}, // verify 1 fail -> immediately attempt 2
			{outcome: cmdOutcomeOK},                // recover 2 exit 0 -> sleep 6s
			{outcome: cmdOutcomeFail, exitCode: 5}, // verify 2 fail -> exhausted
		}
		idx := 0
		m.execFn = func(args []string, timeout time.Duration) cmdExecResult {
			calls = append(calls, args[0])
			res := seq[idx]
			idx++
			return res
		}

		m.checkOnce()
		if !reflect.DeepEqual(calls, []string{"check.sh", "recover.sh", "check.sh", "recover.sh", "check.sh"}) {
			t.Errorf("calls = %v", calls)
		}
		if !reflect.DeepEqual(sleeps, []time.Duration{6 * time.Second, 6 * time.Second}) {
			t.Errorf("sleeps = %v, want two 6s sleeps (no double sleep)", sleeps)
		}
		if len(events) != 1 || events[0].level != notiLevelError || eventRowValue(events[0], "狀態") != scriptEventRecoverFailed {
			t.Errorf("events = %+v", events)
		}
		if !strings.Contains(eventRowValue(events[0], "Recover 結果"), "verify failed") {
			t.Errorf("unexpected Recover 結果: %q", eventRowValue(events[0], "Recover 結果"))
		}
		if !m.inFailure {
			t.Errorf("expected inFailure=true")
		}
	})

	t.Run("recover execErr aborts retries immediately", func(t *testing.T) {
		m := NewScriptMonitor(config.ScriptMonitConfig{
			Name:           "recover-exec-err",
			ScriptPath:     "/opt/scripts",
			CheckCmd:       "check.sh",
			CheckTimeout:   10,
			RecoverCmd:     "missing_recover.sh",
			RecoverTimeout: 20,
			RecoverDelay:   10,
			RecoverCnt:     3,
			Interval:       30,
		}, nil, nil)

		var calls []string
		var sleeps []time.Duration
		var events []scriptNotifyEvent
		m.sleepFn = func(d time.Duration) bool {
			sleeps = append(sleeps, d)
			return true
		}
		m.notifyFn = func(ev scriptNotifyEvent) { events = append(events, ev) }
		seq := []cmdExecResult{
			{outcome: cmdOutcomeFail, exitCode: 1},
			{outcome: cmdOutcomeExecErr, reason: "no such file"},
		}
		idx := 0
		m.execFn = func(args []string, timeout time.Duration) cmdExecResult {
			calls = append(calls, args[0])
			res := seq[idx]
			idx++
			return res
		}

		m.checkOnce()
		if !reflect.DeepEqual(calls, []string{"check.sh", "missing_recover.sh"}) {
			t.Errorf("calls = %v", calls)
		}
		if len(sleeps) != 0 {
			t.Errorf("expected no sleeps on immediate execErr, got %v", sleeps)
		}
		if len(events) != 1 || eventRowValue(events[0], "狀態") != scriptEventRecoverFailed || eventRowValue(events[0], "恢復嘗試次數") != "1/3" {
			t.Errorf("events = %+v", events)
		}
		if !m.inFailure {
			t.Errorf("expected inFailure=true")
		}
	})

	t.Run("verify ckfail stops recovery and triggers ckfail", func(t *testing.T) {
		m := NewScriptMonitor(config.ScriptMonitConfig{
			Name:           "verify-ckfail",
			ScriptPath:     "/opt/scripts",
			CheckCmd:       "check.sh",
			CheckTimeout:   10,
			RecoverCmd:     "recover.sh",
			RecoverTimeout: 20,
			RecoverDelay:   5,
			RecoverCnt:     3,
			Interval:       30,
		}, nil, nil)

		var calls []string
		var events []scriptNotifyEvent
		m.sleepFn = func(d time.Duration) bool { return true }
		m.notifyFn = func(ev scriptNotifyEvent) { events = append(events, ev) }
		seq := []cmdExecResult{
			{outcome: cmdOutcomeFail, exitCode: 1},
			{outcome: cmdOutcomeOK},
			{outcome: cmdOutcomeTimeout, reason: "timeout after 10s"},
		}
		idx := 0
		m.execFn = func(args []string, timeout time.Duration) cmdExecResult {
			calls = append(calls, args[0])
			res := seq[idx]
			idx++
			return res
		}

		m.checkOnce()
		if !reflect.DeepEqual(calls, []string{"check.sh", "recover.sh", "check.sh"}) {
			t.Errorf("calls = %v", calls)
		}
		if len(events) != 1 || eventRowValue(events[0], "狀態") != scriptEventCkfail {
			t.Errorf("events = %+v", events)
		}
		if !m.ckfailActive || m.inFailure {
			t.Errorf("ckfailActive=%v inFailure=%v", m.ckfailActive, m.inFailure)
		}
	})

	t.Run("stopCh cancels during sleep without alerting", func(t *testing.T) {
		stopCh := make(chan struct{})
		m := NewScriptMonitor(config.ScriptMonitConfig{
			Name:         "stop-during-recheck",
			ScriptPath:   "/opt/scripts",
			CheckCmd:     "check.sh",
			CheckTimeout: 10,
			RecheckDelay: 5,
			Interval:     30,
		}, nil, stopCh)

		var events []scriptNotifyEvent
		m.notifyFn = func(ev scriptNotifyEvent) { events = append(events, ev) }
		m.execFn = func(args []string, timeout time.Duration) cmdExecResult {
			close(stopCh)
			return cmdExecResult{outcome: cmdOutcomeFail, exitCode: 1}
		}

		m.checkOnce()
		if len(events) != 0 || m.inFailure {
			t.Errorf("expected no alert on stop, got events=%+v inFailure=%v", events, m.inFailure)
		}
	})
}

func TestScriptMonitorExecReal(t *testing.T) {
	dir := t.TempDir()

	// 1. .sh script without +x and without shebang, with quoted args
	shFile := filepath.Join(dir, "check.sh")
	shContent := "if [ \"$1\" = \"hello world\" ]; then echo \"ok:$2\"; exit 0; else echo \"bad\" >&2; exit 4; fi\n"
	if err := os.WriteFile(shFile, []byte(shContent), 0644); err != nil {
		t.Fatalf("write sh: %v", err)
	}

	m := NewScriptMonitor(config.ScriptMonitConfig{
		Name:       "real-sh",
		ScriptPath: dir,
		CheckCmd:   `check.sh "hello world" arg2`,
	}, nil, nil)

	res := m.execScript(m.cfg.CheckArgs, 5*time.Second)
	if res.outcome != cmdOutcomeOK || res.stdout != "ok:arg2" {
		t.Fatalf("expected OK with stdout ok:arg2, got %+v", res)
	}

	resFail := m.execScript([]string{"check.sh", "nope", "arg2"}, 5*time.Second)
	if resFail.outcome != cmdOutcomeFail || resFail.exitCode != 4 || resFail.stderr != "bad" {
		t.Fatalf("expected Fail exit 4 stderr bad, got %+v", resFail)
	}

	// 2. Non-.sh executable script with shebang
	execNonSh := filepath.Join(dir, "probe.cmd")
	if err := os.WriteFile(execNonSh, []byte("#!/bin/sh\necho direct\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write execNonSh: %v", err)
	}
	resDirect := m.execScript([]string{"probe.cmd"}, 5*time.Second)
	if resDirect.outcome != cmdOutcomeOK || resDirect.stdout != "direct" {
		t.Fatalf("expected OK direct, got %+v", resDirect)
	}

	// 3. Non-.sh without +x -> execErr
	noExecFile := filepath.Join(dir, "noexec.bin")
	if err := os.WriteFile(noExecFile, []byte("#!/bin/sh\nexit 0\n"), 0644); err != nil {
		t.Fatalf("write noExecFile: %v", err)
	}
	resNoExec := m.execScript([]string{"noexec.bin"}, 5*time.Second)
	if resNoExec.outcome != cmdOutcomeExecErr {
		t.Fatalf("expected cmdOutcomeExecErr for non-executable, got %+v", resNoExec)
	}

	// 4. Missing script -> execErr
	resMissing := m.execScript([]string{"missing.sh"}, 5*time.Second)
	if resMissing.outcome != cmdOutcomeExecErr {
		t.Fatalf("expected cmdOutcomeExecErr for missing script, got %+v", resMissing)
	}

	// 5. Timeout kills background child in process group quickly
	timeoutFile := filepath.Join(dir, "hang.sh")
	if err := os.WriteFile(timeoutFile, []byte("sleep 30 &\nwait\n"), 0644); err != nil {
		t.Fatalf("write timeoutFile: %v", err)
	}
	start := time.Now()
	resTO := m.execScript([]string{"hang.sh"}, 200*time.Millisecond)
	elapsed := time.Since(start)
	if resTO.outcome != cmdOutcomeTimeout {
		t.Fatalf("expected cmdOutcomeTimeout, got %+v", resTO)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took too long (%v), process group may not have been killed", elapsed)
	}

	// 6. stopCh cancels in-flight command
	stopCh := make(chan struct{})
	mStop := NewScriptMonitor(config.ScriptMonitConfig{
		Name:       "stop-real",
		ScriptPath: dir,
		CheckCmd:   "hang.sh",
	}, nil, stopCh)
	go func() {
		time.Sleep(150 * time.Millisecond)
		close(stopCh)
	}()
	startStop := time.Now()
	resCancel := mStop.execScript(mStop.cfg.CheckArgs, 10*time.Second)
	if resCancel.outcome != cmdOutcomeCanceled {
		t.Fatalf("expected cmdOutcomeCanceled, got %+v", resCancel)
	}
	if time.Since(startStop) > 3*time.Second {
		t.Fatalf("cancel took too long: %v", time.Since(startStop))
	}
}
