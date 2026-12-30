package monitor

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/BBZero/op-watch-go/config"
	"github.com/BBZero/op-watch-go/logger"
	"github.com/BBZero/op-watch-go/version"
)

const (
	heartbeatMonitTag      = "HeartbeatMonit"
	heartbeatMaxSleep      = 5 * time.Minute
	heartbeatIdleTolerance = 1 * time.Minute
	heartbeatDateLayout    = "2006-01-02"
	heartbeatSubject       = "OpWatch 心跳通知"
	heartbeatMessage       = "OpWatch 運行正常,這是心跳郵件."
)

// HeartbeatMonitor periodically wakes up (at most every 5 minutes) and sends
// an idle heartbeat email at the configured local time when no mail has been
// sent successfully for IdleDays.
type HeartbeatMonitor struct {
	cfg          config.HeartbeatMailConfig
	mailSender   *MailSender
	startTime    time.Time
	monitorCount int
	monitorNames string
	stopCh       <-chan struct{}
	done         chan struct{}
	logtag       string

	lastCheckedDay string
	sendCount      int

	// Optional hooks for unit testing.
	nowFn           func() time.Time
	lastSentAtFn    func() time.Time
	hostUptimeFn    func() float64
	sendNotiFn      func(level, subject, title, message, flag, monitorTag string, rows [][2]string) bool
}

func NewHeartbeatMonitor(hc config.HeartbeatMailConfig, mailSender *MailSender, startTime time.Time, monitorNames []string, stopCh <-chan struct{}) *HeartbeatMonitor {
	m := &HeartbeatMonitor{
		cfg:          hc,
		mailSender:   mailSender,
		startTime:    startTime,
		monitorCount: len(monitorNames),
		monitorNames: strings.Join(monitorNames, ","),
		stopCh:       stopCh,
		done:         make(chan struct{}),
		logtag:       "[" + heartbeatMonitTag + "]",
	}
	// If started at or after today's send_time, skip today and wait until tomorrow.
	if !startTime.Before(todayTarget(startTime, hc.SendHour, hc.SendMinute)) {
		m.lastCheckedDay = startTime.Format(heartbeatDateLayout)
	}
	return m
}

func (m *HeartbeatMonitor) ThreadName() string { return heartbeatMonitTag }

func (m *HeartbeatMonitor) Start() { go m.run() }

func (m *HeartbeatMonitor) Join(timeout time.Duration) bool {
	select {
	case <-m.done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (m *HeartbeatMonitor) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *HeartbeatMonitor) getLastSentAt() time.Time {
	if m.lastSentAtFn != nil {
		return m.lastSentAtFn()
	}
	if m.mailSender != nil {
		return m.mailSender.LastSentAt()
	}
	return m.startTime
}

func (m *HeartbeatMonitor) getHostUptime() float64 {
	if m.hostUptimeFn != nil {
		return m.hostUptimeFn()
	}
	return GetMachineUptime()
}

func (m *HeartbeatMonitor) sendNoti(level, subject, title, message, flag, monitorTag string, rows [][2]string) bool {
	if m.sendNotiFn != nil {
		return m.sendNotiFn(level, subject, title, message, flag, monitorTag, rows)
	}
	if m.mailSender == nil {
		return false
	}
	return m.mailSender.sendNormalNoti(level, subject, title, message, flag, monitorTag, rows)
}

func todayTarget(now time.Time, hour, minute int) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
}

func clampHeartbeatSleep(d time.Duration) time.Duration {
	if d <= 0 {
		return time.Second
	}
	if d > heartbeatMaxSleep {
		return heartbeatMaxSleep
	}
	return d
}

func (m *HeartbeatMonitor) run() {
	logger.Infof("%s monitor thread started, idle_days=%d, send_time=%s",
		m.logtag, m.cfg.IdleDays, m.cfg.SendTime)
	defer func() {
		if r := recover(); r != nil {
			logger.Errorf("%s unexpected exception in monitor: %v", m.logtag, r)
		}
		logger.Infof("%s monitor thread stopped", m.logtag)
		close(m.done)
	}()

	for {
		select {
		case <-m.stopCh:
			return
		default:
		}
		wait := m.step(m.now())
		timer := time.NewTimer(wait)
		select {
		case <-m.stopCh:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (m *HeartbeatMonitor) step(now time.Time) time.Duration {
	todayStr := now.Format(heartbeatDateLayout)
	target := todayTarget(now, m.cfg.SendHour, m.cfg.SendMinute)
	if now.Before(target) {
		return clampHeartbeatSleep(target.Sub(now))
	}
	if m.lastCheckedDay != todayStr {
		m.lastCheckedDay = todayStr
		m.checkAndSend(now)
	}
	tomorrow := time.Date(now.Year(), now.Month(), now.Day()+1, m.cfg.SendHour, m.cfg.SendMinute, 0, 0, now.Location())
	return clampHeartbeatSleep(tomorrow.Sub(m.now()))
}

func (m *HeartbeatMonitor) checkAndSend(now time.Time) {
	lastSent := m.getLastSentAt()
	idle := now.Sub(lastSent)
	threshold := time.Duration(m.cfg.IdleDays)*24*time.Hour - heartbeatIdleTolerance
	if idle < threshold {
		logger.Infof("%s skipped: idle=%s < threshold=%s (last_sent=%s)",
			m.logtag, formatDuration(idle), formatDuration(threshold), lastSent.Format(time.RFC3339))
		return
	}

	nextCount := m.sendCount + 1
	appUptime := formatDuration(now.Sub(m.startTime))
	hostUptime := formatDuration(time.Duration(m.getHostUptime() * float64(time.Second)))
	rows := [][2]string{
		{"OpWatch 版本", version.String()},
		{"程式運行時長", appUptime},
		{"主機 Uptime", hostUptime},
		{"已啟動監控數量", strconv.Itoa(m.monitorCount)},
		{"已啟動監控名稱", m.monitorNames},
	}

	flag := flagPrefix + "heartbeat-" + strconv.Itoa(nextCount)
	logger.Infof("%s sending heartbeat #%d (idle=%s, last_sent=%s)",
		m.logtag, nextCount, formatDuration(idle), lastSent.Format(time.RFC3339))
	if m.sendNoti(notiLevelInfo, heartbeatSubject, heartbeatSubject, heartbeatMessage, flag, m.logtag, rows) {
		m.sendCount = nextCount
		logger.Infof("%s heartbeat #%d sent successfully", m.logtag, nextCount)
	} else {
		logger.Warnf("%s heartbeat #%d send failed; will retry next day at %s", m.logtag, nextCount, m.cfg.SendTime)
	}
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	totalSeconds := int64(d / time.Second)
	days := totalSeconds / 86400
	hours := (totalSeconds % 86400) / 3600
	minutes := (totalSeconds % 3600) / 60
	seconds := totalSeconds % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, hours, minutes)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	case minutes > 0:
		return fmt.Sprintf("%dm", minutes)
	default:
		return fmt.Sprintf("%ds", seconds)
	}
}
