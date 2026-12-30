package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseScriptCmd(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    []string
		wantErr bool
	}{
		{
			name: "simple script",
			raw:  "check.sh",
			want: []string{"check.sh"},
		},
		{
			name: "args with paths and quotes",
			raw:  `check_svc.sh --url "http://127.0.0.1/health" --file '/var/log/app.log' --msg "hello \"world\""`,
			want: []string{"check_svc.sh", "--url", "http://127.0.0.1/health", "--file", "/var/log/app.log", "--msg", `hello "world"`},
		},
		{
			name: "escaped space outside quotes",
			raw:  `check.sh arg\ with\ space`,
			want: []string{"check.sh", "arg with space"},
		},
		{
			name:    "absolute path in cmd",
			raw:     "/tmp/check.sh",
			wantErr: true,
		},
		{
			name:    "relative dot slash in cmd",
			raw:     "./check.sh",
			wantErr: true,
		},
		{
			name:    "relative subdir in cmd",
			raw:     "sub/check.sh",
			wantErr: true,
		},
		{
			name:    "backslash in quoted cmd",
			raw:     `'sub\check.sh'`,
			wantErr: true,
		},
		{
			name:    "escaped backslash in cmd",
			raw:     `sub\\check.sh`,
			wantErr: true,
		},
		{
			name:    "dot cmd",
			raw:     ".",
			wantErr: true,
		},
		{
			name:    "dotdot cmd",
			raw:     "..",
			wantErr: true,
		},
		{
			name:    "empty quoted script name",
			raw:     `"" --flag`,
			wantErr: true,
		},
		{
			name:    "unclosed single quote",
			raw:     `check.sh 'unclosed`,
			wantErr: true,
		},
		{
			name:    "unclosed double quote",
			raw:     `check.sh "unclosed`,
			wantErr: true,
		},
		{
			name:    "trailing backslash",
			raw:     `check.sh foo\`,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseScriptCmd(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseScriptCmd(%q) expected error, got %v", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseScriptCmd(%q) unexpected error: %v", tc.raw, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParseScriptCmd(%q) = %#v, want %#v", tc.raw, got, tc.want)
			}
		})
	}
}

func writeTempConfig(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "watch.json")
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	return p
}

func TestLoadScriptMonit(t *testing.T) {
	t.Run("script_path precedence, clamping, and skipping empty", func(t *testing.T) {
		p := writeTempConfig(t, `{
			"script_monit": {
				"script_path": "/opt/scripts/",
				"monitors": [
					{
						"name": "",
						"check_cmd": "a.sh"
					},
					{
						"name": "no-cmd",
						"check_cmd": "   "
					},
					{
						"name": "inherit-and-defaults",
						"check_cmd": "check_a.sh --path /var/tmp/x",
						"recheck_delay": -5,
						"recover_cmd": "recover_a.sh 'arg one'",
						"recover_cnt": 0
					},
					{
						"name": "override-and-clamp",
						"interval": 1,
						"script_path": "/custom/bin/",
						"check_cmd": "probe.py",
						"check_timeout": 999,
						"recheck_delay": 999,
						"recover_cmd": "fix.py",
						"recover_timeout": 999,
						"recover_delay": 999,
						"recover_cnt": 99
					}
				]
			}
		}`)

		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load unexpected error: %v", err)
		}
		if cfg.ScriptMonit == nil {
			t.Fatalf("expected ScriptMonit non-nil")
		}
		if cfg.ScriptMonit.ScriptPath != "/opt/scripts" {
			t.Errorf("section ScriptPath = %q, want %q", cfg.ScriptMonit.ScriptPath, "/opt/scripts")
		}
		if len(cfg.ScriptMonit.Monitors) != 2 {
			t.Fatalf("len(Monitors) = %d, want 2", len(cfg.ScriptMonit.Monitors))
		}

		m0 := cfg.ScriptMonit.Monitors[0]
		if m0.ScriptPath != "/opt/scripts" {
			t.Errorf("m0.ScriptPath = %q, want /opt/scripts", m0.ScriptPath)
		}
		if m0.Interval != DefaultScriptInterval || m0.CheckTimeout != DefaultScriptCheckTimeout ||
			m0.RecheckDelay != 0 || m0.RecoverTimeout != DefaultScriptRecoverTimeout ||
			m0.RecoverDelay != DefaultScriptRecoverDelay || m0.RecoverCnt != 0 {
			t.Errorf("m0 defaults unexpected: %+v", m0)
		}
		if !reflect.DeepEqual(m0.CheckArgs, []string{"check_a.sh", "--path", "/var/tmp/x"}) {
			t.Errorf("m0.CheckArgs = %#v", m0.CheckArgs)
		}
		if !reflect.DeepEqual(m0.RecoverArgs, []string{"recover_a.sh", "arg one"}) {
			t.Errorf("m0.RecoverArgs = %#v", m0.RecoverArgs)
		}

		m1 := cfg.ScriptMonit.Monitors[1]
		if m1.ScriptPath != "/custom/bin" {
			t.Errorf("m1.ScriptPath = %q, want /custom/bin", m1.ScriptPath)
		}
		if m1.Interval != MinScriptInterval || m1.CheckTimeout != MaxScriptCheckTimeout ||
			m1.RecheckDelay != MaxScriptRecheckDelay || m1.RecoverTimeout != MaxScriptRecoverTimeout ||
			m1.RecoverDelay != MaxScriptRecoverDelay || m1.RecoverCnt != MaxScriptRecoverCnt {
			t.Errorf("m1 clamping unexpected: %+v", m1)
		}
	})

	t.Run("default script_path when omitted", func(t *testing.T) {
		p := writeTempConfig(t, `{
			"script_monit": {
				"monitors": [
					{ "name": "s1", "check_cmd": "s1.sh" }
				]
			}
		}`)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load unexpected error: %v", err)
		}
		if cfg.ScriptMonit.ScriptPath != DefaultScriptPath {
			t.Errorf("section ScriptPath = %q, want %q", cfg.ScriptMonit.ScriptPath, DefaultScriptPath)
		}
		if cfg.ScriptMonit.Monitors[0].ScriptPath != DefaultScriptPath {
			t.Errorf("monitor ScriptPath = %q, want %q", cfg.ScriptMonit.Monitors[0].ScriptPath, DefaultScriptPath)
		}
	})

	errorCases := []struct {
		name    string
		json    string
		wantSub string
	}{
		{
			name:    "relative section script_path",
			json:    `{"script_monit": {"script_path": "scripts", "monitors": []}}`,
			wantSub: "script_monit.script_path",
		},
		{
			name:    "relative monitor script_path",
			json:    `{"script_monit": {"monitors": [{"name": "m1", "script_path": "./scripts", "check_cmd": "a.sh"}]}}`,
			wantSub: "m1",
		},
		{
			name:    "path in check_cmd",
			json:    `{"script_monit": {"monitors": [{"name": "m1", "check_cmd": "/tmp/a.sh"}]}}`,
			wantSub: "check_cmd",
		},
		{
			name:    "path in recover_cmd",
			json:    `{"script_monit": {"monitors": [{"name": "m1", "check_cmd": "a.sh", "recover_cmd": "./fix.sh"}]}}`,
			wantSub: "recover_cmd",
		},
		{
			name:    "unclosed quote in check_cmd",
			json:    `{"script_monit": {"monitors": [{"name": "m1", "check_cmd": "a.sh 'oops"}]}}`,
			wantSub: "check_cmd",
		},
	}

	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTempConfig(t, tc.json)
			_, err := Load(p)
			if err == nil {
				t.Fatalf("Load expected error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestLoadMachineUpdelayClamping(t *testing.T) {
	tests := []struct {
		name string
		json string
		want int
	}{
		{"negative clamped to 0", `{"machine_updelay": -10}`, 0},
		{"at max kept", `{"machine_updelay": 1800}`, MaxMachineUpdelay},
		{"above max clamped to 1800", `{"machine_updelay": 2000}`, MaxMachineUpdelay},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTempConfig(t, tc.json)
			cfg, err := Load(p)
			if err != nil {
				t.Fatalf("Load unexpected error: %v", err)
			}
			if cfg.MachineUpdelay != tc.want {
				t.Errorf("MachineUpdelay = %d, want %d", cfg.MachineUpdelay, tc.want)
			}
		})
	}
}

func TestLoadHeartbeatMail(t *testing.T) {
	t.Run("defaults when fields omitted", func(t *testing.T) {
		p := writeTempConfig(t, `{"heartbeat_mail": {"enable": true}}`)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load unexpected error: %v", err)
		}
		hb := cfg.HeartbeatMail
		if hb == nil {
			t.Fatalf("expected HeartbeatMail non-nil")
		}
		if !hb.Enable || hb.IdleDays != DefaultHeartbeatIdleDays ||
			hb.SendTime != DefaultHeartbeatSendTime || hb.SendHour != 9 || hb.SendMinute != 0 {
			t.Errorf("unexpected defaults: %+v", hb)
		}
	})

	t.Run("clamping and single-digit hour normalization", func(t *testing.T) {
		p := writeTempConfig(t, `{"heartbeat_mail": {"enable": true, "idle_days": 999, "send_time": " 8:05 "}}`)
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load unexpected error: %v", err)
		}
		hb := cfg.HeartbeatMail
		if hb.IdleDays != MaxHeartbeatIdleDays || hb.SendTime != "08:05" || hb.SendHour != 8 || hb.SendMinute != 5 {
			t.Errorf("unexpected config: %+v", hb)
		}

		p2 := writeTempConfig(t, `{"heartbeat_mail": {"enable": true, "idle_days": -3, "send_time": "23:59"}}`)
		cfg2, err := Load(p2)
		if err != nil {
			t.Fatalf("Load unexpected error: %v", err)
		}
		hb2 := cfg2.HeartbeatMail
		if hb2.IdleDays != DefaultHeartbeatIdleDays || hb2.SendTime != "23:59" || hb2.SendHour != 23 || hb2.SendMinute != 59 {
			t.Errorf("unexpected config2: %+v", hb2)
		}
	})

	invalidTimes := []string{"9", "24:00", "12:60", "09:5", "ab:cd", "09:00:00", "-1:00"}
	for _, raw := range invalidTimes {
		t.Run("invalid send_time "+raw, func(t *testing.T) {
			p := writeTempConfig(t, `{"heartbeat_mail": {"enable": true, "send_time": "`+raw+`"}}`)
			if _, err := Load(p); err == nil {
				t.Fatalf("expected error for send_time %q, got nil", raw)
			}
		})
	}
}
