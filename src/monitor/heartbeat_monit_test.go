package monitor

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BBZero/op-watch-go/config"
	"github.com/BBZero/op-watch-go/version"
)

func TestHeartbeatStepSleepChunking(t *testing.T) {
	loc := time.Local
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, loc)
	m := NewHeartbeatMonitor(config.HeartbeatMailConfig{
		Enable:     true,
		IdleDays:   30,
		SendTime:   "09:00",
		SendHour:   9,
		SendMinute: 0,
	}, nil, start, []string{"ProcessMonit-app"}, nil)
	m.lastSentAtFn = func() time.Time { return start }

	// More than 5 minutes before target -> capped at 5 minutes.
	cur := time.Date(2026, 12, 1, 8, 40, 0, 0, loc)
	m.nowFn = func() time.Time { return cur }
	if got := m.step(cur); got != 5*time.Minute {
		t.Errorf("wait = %v, want 5m", got)
	}

	// Less than 5 minutes before target -> exact remaining duration.
	cur = time.Date(2026, 12, 1, 8, 57, 30, 0, loc)
	m.nowFn = func() time.Time { return cur }
	if got := m.step(cur); got != 2*time.Minute+30*time.Second {
		t.Errorf("wait = %v, want 2m30s", got)
	}
}

func TestHeartbeatStartupAfterSendTimeSkipsToday(t *testing.T) {
	loc := time.Local
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, loc)
	m := NewHeartbeatMonitor(config.HeartbeatMailConfig{
		Enable:     true,
		IdleDays:   1,
		SendTime:   "09:00",
		SendHour:   9,
		SendMinute: 0,
	}, nil, start, []string{"MemoryMonit"}, nil)

	sent := 0
	m.lastSentAtFn = func() time.Time { return start.Add(-48 * time.Hour) }
	m.sendNotiFn = func(level, subject, title, message, flag, monitorTag string, rows [][2]string) bool {
		sent++
		return true
	}
	m.nowFn = func() time.Time { return start }

	wait := m.step(start)
	if sent != 0 {
		t.Fatalf("expected 0 sends on startup day after send_time, got %d", sent)
	}
	if wait != 5*time.Minute {
		t.Errorf("wait = %v, want 5m", wait)
	}
}

func TestHeartbeatIdleToleranceAndDedup(t *testing.T) {
	loc := time.Local
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, loc)
	lastSent := time.Date(2026, 12, 1, 9, 0, 30, 0, loc)
	m := NewHeartbeatMonitor(config.HeartbeatMailConfig{
		Enable:     true,
		IdleDays:   30,
		SendTime:   "09:00",
		SendHour:   9,
		SendMinute: 0,
	}, nil, start, []string{"ProcessMonit-a", "DiskMonit-root"}, nil)
	m.hostUptimeFn = func() float64 { return float64((40*86400 + 2*3600 + 5*60)) }
	m.lastSentAtFn = func() time.Time { return lastSent }

	type captured struct {
		level, subject, title, message, flag string
		rows                                 [][2]string
	}
	var got []captured
	m.sendNotiFn = func(level, subject, title, message, flag, monitorTag string, rows [][2]string) bool {
		got = append(got, captured{level, subject, title, message, flag, rows})
		lastSent = m.now()
		return true
	}

	// 30d - 2m -> must not trigger.
	tBefore := time.Date(2026, 12, 31, 8, 58, 30, 0, loc)
	m.nowFn = func() time.Time { return tBefore }
	m.checkAndSend(tBefore)
	if len(got) != 0 {
		t.Fatalf("expected no send at 30d-2m, got %d", len(got))
	}

	// 30d - 30s -> within 1-minute tolerance, must trigger.
	tAt := time.Date(2026, 12, 31, 9, 0, 0, 0, loc)
	m.nowFn = func() time.Time { return tAt }
	m.step(tAt)
	if len(got) != 1 {
		t.Fatalf("expected 1 send at 30d-30s, got %d", len(got))
	}

	// Same day second wake-up -> deduplicated.
	tLater := time.Date(2026, 12, 31, 9, 5, 0, 0, loc)
	m.nowFn = func() time.Time { return tLater }
	m.step(tLater)
	if len(got) != 1 {
		t.Fatalf("expected same-day dedup, got %d sends", len(got))
	}

	ev := got[0]
	if ev.level != notiLevelInfo || ev.subject != heartbeatSubject || ev.title != heartbeatSubject {
		t.Errorf("unexpected meta: %+v", ev)
	}
	if ev.message != "OpWatch 運行正常,這是心跳郵件." {
		t.Errorf("message = %q", ev.message)
	}
	if ev.flag != flagPrefix+"heartbeat-1" {
		t.Errorf("flag = %q", ev.flag)
	}
	wantRows := map[string]string{
		"OpWatch 版本": version.String(),
		"程式運行時長":     "30d 1h 0m",
		"主機 Uptime":  "40d 2h 5m",
		"已啟動監控數量":    "2",
		"已啟動監控名稱":    "ProcessMonit-a,DiskMonit-root",
	}
	if len(ev.rows) != len(wantRows) {
		t.Fatalf("rows len = %d, want %d (%+v)", len(ev.rows), len(wantRows), ev.rows)
	}
	for _, r := range ev.rows {
		if wantRows[r[0]] != r[1] {
			t.Errorf("row[%q] = %q, want %q", r[0], r[1], wantRows[r[0]])
		}
	}
}

func TestHeartbeatFailedSendRetriesNextDay(t *testing.T) {
	loc := time.Local
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, loc)
	lastSent := time.Date(2026, 12, 1, 9, 0, 0, 0, loc)
	m := NewHeartbeatMonitor(config.HeartbeatMailConfig{
		Enable:     true,
		IdleDays:   1,
		SendTime:   "09:00",
		SendHour:   9,
		SendMinute: 0,
	}, nil, start, []string{"MemoryMonit"}, nil)
	m.lastSentAtFn = func() time.Time { return lastSent }

	attempts := 0
	m.sendNotiFn = func(level, subject, title, message, flag, monitorTag string, rows [][2]string) bool {
		attempts++
		if attempts == 1 {
			return false
		}
		lastSent = m.now()
		return true
	}

	day2 := time.Date(2026, 12, 2, 9, 0, 0, 0, loc)
	m.nowFn = func() time.Time { return day2 }
	m.step(day2)
	if attempts != 1 || m.sendCount != 0 {
		t.Fatalf("day2: attempts=%d sendCount=%d", attempts, m.sendCount)
	}

	// Next day retries because lastSent was not updated on failure.
	day3 := time.Date(2026, 12, 3, 9, 0, 0, 0, loc)
	m.nowFn = func() time.Time { return day3 }
	m.step(day3)
	if attempts != 2 || m.sendCount != 1 {
		t.Fatalf("day3: attempts=%d sendCount=%d", attempts, m.sendCount)
	}
}

func TestHeartbeatRecentMailResetsIdleTimer(t *testing.T) {
	loc := time.Local
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, loc)
	m := NewHeartbeatMonitor(config.HeartbeatMailConfig{
		Enable:     true,
		IdleDays:   30,
		SendTime:   "09:00",
		SendHour:   9,
		SendMinute: 0,
	}, nil, start, []string{"MemoryMonit"}, nil)
	recent := time.Date(2026, 12, 20, 12, 0, 0, 0, loc)
	m.lastSentAtFn = func() time.Time { return recent }
	sent := 0
	m.sendNotiFn = func(level, subject, title, message, flag, monitorTag string, rows [][2]string) bool {
		sent++
		return true
	}

	day31 := time.Date(2026, 12, 31, 9, 0, 0, 0, loc)
	m.nowFn = func() time.Time { return day31 }
	m.step(day31)
	if sent != 0 {
		t.Fatalf("expected no heartbeat when mail sent recently, got %d", sent)
	}
}

func TestMailSenderLastSentAt(t *testing.T) {
	dir := t.TempDir()
	okScript := filepath.Join(dir, "ok.sh")
	failScript := filepath.Join(dir, "fail.sh")
	if err := os.WriteFile(okScript, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write okScript: %v", err)
	}
	if err := os.WriteFile(failScript, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatalf("write failScript: %v", err)
	}

	// Non-zero exit must not update LastSentAt.
	failSender := NewMailSender(failScript, true)
	initialFail := failSender.LastSentAt()
	time.Sleep(15 * time.Millisecond)
	if ok := failSender.sendNormalNoti("info", "s", "t", "m", "f", "[Test]", nil); ok {
		t.Fatalf("expected sendNormalNoti to return false on exit 1")
	}
	if !failSender.LastSentAt().Equal(initialFail) {
		t.Errorf("LastSentAt changed on failure: got %v, want %v", failSender.LastSentAt(), initialFail)
	}

	// Missing binary must not update LastSentAt.
	missSender := NewMailSender(filepath.Join(dir, "nonexistent"), true)
	initialMiss := missSender.LastSentAt()
	time.Sleep(15 * time.Millisecond)
	if ok := missSender.sendNormalNoti("info", "s", "t", "m", "f", "[Test]", nil); ok {
		t.Fatalf("expected sendNormalNoti to return false on missing command")
	}
	if !missSender.LastSentAt().Equal(initialMiss) {
		t.Errorf("LastSentAt changed on missing command: got %v, want %v", missSender.LastSentAt(), initialMiss)
	}

	// Exit 0 must update LastSentAt.
	okSender := NewMailSender(okScript, true)
	initialOK := okSender.LastSentAt()
	time.Sleep(15 * time.Millisecond)
	if ok := okSender.sendNormalNoti("info", "s", "t", "m", "f", "[Test]", nil); !ok {
		t.Fatalf("expected sendNormalNoti to return true on exit 0")
	}
	if !okSender.LastSentAt().After(initialOK) {
		t.Errorf("LastSentAt did not advance on success: got %v, initial %v", okSender.LastSentAt(), initialOK)
	}
}

func TestHeartbeatMonitorStartJoin(t *testing.T) {
	stopCh := make(chan struct{})
	m := NewHeartbeatMonitor(config.HeartbeatMailConfig{
		Enable:     true,
		IdleDays:   30,
		SendTime:   "09:00",
		SendHour:   9,
		SendMinute: 0,
	}, nil, time.Now(), []string{"MemoryMonit"}, stopCh)
	m.Start()
	close(stopCh)
	if !m.Join(2 * time.Second) {
		t.Fatalf("HeartbeatMonitor did not stop within timeout")
	}
}
