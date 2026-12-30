package config

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

const (
	DefaultProcessInterval  = 30
	DefaultDiskInterval     = 120
	DefaultMachineUpdelay   = 20
	MaxMachineUpdelay       = 30 * 60
	DefaultProcessCycle     = 1
	DefaultDiskCycle        = 1
	DefaultDiskCkTimeout    = 10
	DefaultProcessCkTimeout = 10
	DefaultEnable           = true
	DefaultEnableNoti       = true

	DefaultMemInterval         = 60
	DefaultMemRecheckInterval  = 10
	DefaultMemRecheckCnt       = 3
	DefaultMemWarnThreshold    = 80.0
	DefaultMemRecoverThreshold = 75.0
	DefaultMemWarnAvailBytes   = 256 * 1024 * 1024

	MaxMemInterval        = 3600
	MaxMemRecheckInterval = 600
	MaxMemRecheckCnt      = 1000

	DefaultLogLevel   = "INFO"
	DefaultLogMaxSize = 10
	DefaultLogMaxNum  = 5

	maxConfigFileSize = 1024 * 1024

	MaxInterval     = 2 * 60 * 60 //2h
	MaxCheckTimeout = 60

	MinProcessInterval = 2
	MinDiskInterval    = 5

	MinDiskCheckTimeout    = 5
	MinProcessCheckTimeout = 5

	DefaultMysqlReplInterval   = 300
	MinMysqlReplInterval       = 120
	MaxMysqlReplInterval       = 24 * 60 * 60
	DefaultMysqlReplCycle      = 1
	MaxMysqlReplCycle          = 100
	MinMysqlReplRecheckDelay   = 20
	MaxMysqlReplRecheckDelay   = 180
	DefaultMysqlConnectTimeout = 10
	DefaultMysqlPort           = 3306

	DefaultMysqlAliveInterval        = 30
	DefaultMysqlAliveRecheckInterval = 10
	DefaultMysqlAliveRecheckCnt      = 3
	MaxInterval24h                   = 24 * 60 * 60
	DefaultMysqlIP                   = "127.0.0.1"

	DefaultScriptPath           = "/etc/opwatch/scripts"
	DefaultScriptInterval       = 60
	MinScriptInterval           = 5
	MaxScriptInterval           = MaxInterval24h
	DefaultScriptCheckTimeout   = 10
	MinScriptCheckTimeout       = 1
	MaxScriptCheckTimeout       = 300
	MaxScriptRecheckDelay       = 600
	DefaultScriptRecoverTimeout = 30
	MinScriptRecoverTimeout     = 1
	MaxScriptRecoverTimeout     = 600
	DefaultScriptRecoverDelay   = 10
	MaxScriptRecoverDelay       = 600
	MaxScriptRecoverCnt         = 10

	DefaultHeartbeatIdleDays = 30
	MinHeartbeatIdleDays     = 1
	MaxHeartbeatIdleDays     = 365
	DefaultHeartbeatSendTime = "09:00"
)

func checkCfgFile(path string) error {
	fileinfo, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("config file not found: %s", path)
		}
		return fmt.Errorf("failed to stat config file %s: %w", path, err)
	}
	if !fileinfo.Mode().IsRegular() {
		return fmt.Errorf("config path is not a file: %s", path)
	}
	const maxConfigSize = 1024 * 1024 // 1MB
	if fileinfo.Size() > maxConfigSize {
		return fmt.Errorf("config file too big (%d bytes): %s", fileinfo.Size(), path)
	}
	return nil
}
func stripCommentLines(r io.Reader) ([]byte, error) {
	var buf bytes.Buffer
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" ||
			strings.HasPrefix(trimmed, "//") ||
			strings.HasPrefix(trimmed, "#") {
			continue
		}
		buf.WriteString(line)
		buf.WriteByte('\n')
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func clamp(val, min, max, defaultval int) int {
	if val <= 0 {
		return defaultval
	}
	if val < min {
		return min
	}
	if val > max {
		return max
	}
	return val
}

// ParseScriptCmd splits a script command string into script name and arguments,
// supporting whitespace, single/double quotes, and backslash escapes outside single quotes.
// The script name (first token) must not contain path separators or be "." / "..".
func ParseScriptCmd(raw string) ([]string, error) {
	const (
		quoteNone = iota
		quoteSingle
		quoteDouble
	)
	var tokens []string
	var cur strings.Builder
	inToken := false
	quote := quoteNone

	runes := []rune(raw)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch quote {
		case quoteSingle:
			if r == '\'' {
				quote = quoteNone
			} else {
				cur.WriteRune(r)
			}
		case quoteDouble:
			switch r {
			case '"':
				quote = quoteNone
			case '\\':
				if i+1 >= len(runes) {
					return nil, fmt.Errorf("unclosed double quote in script command")
				}
				next := runes[i+1]
				if next == '"' || next == '\\' {
					cur.WriteRune(next)
					i++
				} else {
					cur.WriteRune(r)
				}
			default:
				cur.WriteRune(r)
			}
		default:
			switch {
			case unicode.IsSpace(r):
				if inToken {
					tokens = append(tokens, cur.String())
					cur.Reset()
					inToken = false
				}
			case r == '\'':
				quote = quoteSingle
				inToken = true
			case r == '"':
				quote = quoteDouble
				inToken = true
			case r == '\\':
				if i+1 >= len(runes) {
					return nil, fmt.Errorf("trailing backslash in script command")
				}
				i++
				cur.WriteRune(runes[i])
				inToken = true
			default:
				cur.WriteRune(r)
				inToken = true
			}
		}
	}

	if quote == quoteSingle {
		return nil, fmt.Errorf("unclosed single quote in script command")
	}
	if quote == quoteDouble {
		return nil, fmt.Errorf("unclosed double quote in script command")
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}

	if len(tokens) > 0 {
		scriptName := tokens[0]
		if scriptName == "" || scriptName == "." || scriptName == ".." || strings.ContainsAny(scriptName, "/\\") {
			return nil, fmt.Errorf("script command %q must not include a path", scriptName)
		}
	}
	return tokens, nil
}

// Load reads and parses the JSON config file. Missing or invalid values fall
// back to defaults; invalid disk monitor thresholds abort with an error.
func Load(path string) (*Config, error) {
	if err := checkCfgFile(path); err != nil {
		return nil, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config: %v", err)
	}
	filtered, errFilter := stripCommentLines(bytes.NewReader(data))
	if errFilter != nil {
		return nil, errFilter
	}

	cfg := defaultConfig()
	if err := json.Unmarshal(filtered, cfg); err != nil {
		return nil, fmt.Errorf("failed to read config: %v", err)
	}

	// check and validate parameter
	if cfg.ProcessMonit != nil {
		cfg.ProcessMonit.Interval = clamp(cfg.ProcessMonit.Interval,
			MinProcessInterval, MaxInterval, DefaultProcessInterval)
		cfg.ProcessMonit.CkTimeout = clamp(cfg.ProcessMonit.CkTimeout,
			MinProcessCheckTimeout, MaxCheckTimeout, DefaultProcessCkTimeout)
		cfg.ProcessMonit.Cycle = clamp(cfg.ProcessMonit.Cycle,
			1, 1000, DefaultProcessCycle)
	}

	if cfg.DiskMonit != nil {
		cfg.DiskMonit.Interval = clamp(cfg.DiskMonit.Interval,
			MinDiskInterval, MaxInterval, DefaultDiskInterval)
		cfg.DiskMonit.CkTimeout = clamp(cfg.DiskMonit.CkTimeout,
			MinDiskCheckTimeout, MaxCheckTimeout, DefaultDiskCkTimeout)
		cfg.DiskMonit.Cycle = clamp(cfg.DiskMonit.Cycle,
			1, 1000, DefaultDiskCycle)
	}

	if cfg.MachineUpdelay < 0 {
		cfg.MachineUpdelay = 0
	} else if cfg.MachineUpdelay > MaxMachineUpdelay {
		cfg.MachineUpdelay = MaxMachineUpdelay
	}

	if cfg.Log.Level == "" {
		cfg.Log.Level = DefaultLogLevel
	}
	if cfg.Log.MaxSize <= 0 {
		cfg.Log.MaxSize = DefaultLogMaxSize
	} else if cfg.Log.MaxSize > 1024 {
		cfg.Log.MaxSize = 1024
	}

	if cfg.Log.MaxNum <= 0 {
		cfg.Log.MaxNum = DefaultLogMaxNum
	} else if cfg.Log.MaxNum > 20 {
		cfg.Log.MaxNum = 20
	}

	if cfg.MemMonit != nil {
		mem := cfg.MemMonit
		mem.Name = "Memory"
		mem.WarnAvailableBytes = DefaultMemWarnAvailBytes
		mem.Interval = clamp(mem.Interval, 1, MaxMemInterval, DefaultMemInterval)
		mem.RecheckInterval = clamp(mem.RecheckInterval, 1, MaxMemRecheckInterval, DefaultMemRecheckInterval)
		mem.RecheckCnt = clamp(mem.RecheckCnt, 1, MaxMemRecheckCnt, DefaultMemRecheckCnt)
		if mem.RecoverThreshold < 5 || mem.RecoverThreshold > 99 ||
			mem.WarnThreshold < 5 || mem.WarnThreshold > 99 {
			return nil, fmt.Errorf("memory thresholds must be in the range [5, 99]: warn=%v, recover=%v",
				mem.WarnThreshold, mem.RecoverThreshold)
		}
		if mem.RecoverThreshold+1 >= mem.WarnThreshold {
			return nil, fmt.Errorf("invalid memory thresholds: expected recover + 1 <= warn, got warn=%v, recover=%v",
				mem.WarnThreshold, mem.RecoverThreshold)
		}
	}

	if cfg.MysqlAliveMonit != nil {
		a := cfg.MysqlAliveMonit
		a.Interval = clamp(a.Interval, 1, MaxInterval24h, DefaultMysqlAliveInterval)
		a.RecheckInterval = clamp(a.RecheckInterval, 1, 60, DefaultMysqlAliveRecheckInterval)
		a.RecheckCnt = clamp(a.RecheckCnt, 2, 10, DefaultMysqlAliveRecheckCnt)
		a.Port = clamp(a.Port, 1, 65535, DefaultMysqlPort)
	}

	if cfg.MysqlReplMonit != nil {
		r := cfg.MysqlReplMonit
		r.Interval = clamp(r.Interval, MinMysqlReplInterval, MaxMysqlReplInterval, DefaultMysqlReplInterval)
		r.Cycle = clamp(r.Cycle, 1, MaxMysqlReplCycle, DefaultMysqlReplCycle)
		// 0 disables the double check
		if r.RecheckDelay < 0 {
			r.RecheckDelay = 0
		} else if r.RecheckDelay > 0 {
			r.RecheckDelay = clamp(r.RecheckDelay, MinMysqlReplRecheckDelay, MaxMysqlReplRecheckDelay, MinMysqlReplRecheckDelay)
		}
		r.ConnectTimeout = clamp(r.ConnectTimeout, 1, MaxCheckTimeout, DefaultMysqlConnectTimeout)
		r.Port = clamp(r.Port, 1, 65535, DefaultMysqlPort)
		r.IP = strings.TrimSpace(r.IP)
		if r.IP == "" {
			r.IP = DefaultMysqlIP
		}
	}

	if cfg.ProcessMonit != nil && len(cfg.ProcessMonit.Monitors) > 0 {
		var processes []ProcessMonitConfig
		for i, pc := range cfg.ProcessMonit.Monitors {
			pc.Name = strings.TrimSpace(pc.Name)
			pc.Pattern = strings.TrimSpace(pc.Pattern)
			if pc.Name == "" {
				fmt.Printf("Invalid process monitor name (index %d) ignored\n", i)
				continue
			}
			if pc.Pattern == "" {
				fmt.Printf("Empty process match for %s ignored\n", pc.Name)
				continue
			}
			pc.Interval = cfg.ProcessMonit.Interval
			pc.FailCycle = cfg.ProcessMonit.Cycle
			processes = append(processes, pc)
		}
		cfg.ProcessMonit.Monitors = processes
	}

	if cfg.DiskMonit != nil && len(cfg.DiskMonit.Monitors) > 0 {
		var disks []DiskMonitConfig
		for i, dc := range cfg.DiskMonit.Monitors {
			dc.Name = strings.TrimSpace(dc.Name)
			dc.Path = strings.TrimSpace(dc.Path)
			if dc.Name == "" {
				fmt.Printf("Invalid disk monitor name (index %d) ignored\n", i)
				continue
			}
			if dc.Path == "" {
				fmt.Printf("Empty disk path for %s ignored\n", dc.Name)
				continue
			}
			if dc.ExceedThreshold < 1 || dc.ExceedThreshold > 99 ||
				dc.RecoverThreshold < 1 || dc.RecoverThreshold > 99 {
				fmt.Printf("Invalid threshold for %s, must be 1-99: warn=%v, recover=%v\n",
					dc.Name, dc.ExceedThreshold, dc.RecoverThreshold)
				return nil, fmt.Errorf("invalid threshold for %s, must be 1-99: warn=%v, recover=%v",
					dc.Name, dc.ExceedThreshold, dc.RecoverThreshold)
			}
			if dc.RecoverThreshold >= dc.ExceedThreshold {
				fmt.Printf("Invalid threshold for %s, recover (%v) must be less than warn (%v)\n",
					dc.Name, dc.RecoverThreshold, dc.ExceedThreshold)
				return nil, fmt.Errorf("invalid threshold for %s, recover (%v) must be less than warn (%v)",
					dc.Name, dc.RecoverThreshold, dc.ExceedThreshold)
			}
			dc.Interval = cfg.DiskMonit.Interval
			dc.FailCycle = cfg.DiskMonit.Cycle
			disks = append(disks, dc)
		}
		cfg.DiskMonit.Monitors = disks
	}

	if cfg.ScriptMonit != nil {
		secPath := strings.TrimSpace(cfg.ScriptMonit.ScriptPath)
		if secPath == "" {
			secPath = DefaultScriptPath
		} else {
			if !filepath.IsAbs(secPath) {
				return nil, fmt.Errorf("script_monit.script_path must be an absolute path, got %q", secPath)
			}
			secPath = filepath.Clean(secPath)
		}
		cfg.ScriptMonit.ScriptPath = secPath

		var scripts []ScriptMonitConfig
		for i, sc := range cfg.ScriptMonit.Monitors {
			sc.Name = strings.TrimSpace(sc.Name)
			sc.CheckCmd = strings.TrimSpace(sc.CheckCmd)
			if sc.Name == "" {
				fmt.Printf("Invalid script monitor name (index %d) ignored\n", i)
				continue
			}
			if sc.CheckCmd == "" {
				fmt.Printf("Empty check_cmd for %s ignored\n", sc.Name)
				continue
			}

			sc.ScriptPath = strings.TrimSpace(sc.ScriptPath)
			if sc.ScriptPath == "" {
				sc.ScriptPath = secPath
			} else {
				if !filepath.IsAbs(sc.ScriptPath) {
					return nil, fmt.Errorf("script monitor %q script_path must be an absolute path, got %q", sc.Name, sc.ScriptPath)
				}
				sc.ScriptPath = filepath.Clean(sc.ScriptPath)
			}

			checkArgs, err := ParseScriptCmd(sc.CheckCmd)
			if err != nil {
				return nil, fmt.Errorf("invalid check_cmd for script monitor %q: %w", sc.Name, err)
			}
			if len(checkArgs) == 0 {
				fmt.Printf("Empty check_cmd for %s ignored\n", sc.Name)
				continue
			}

			sc.RecoverCmd = strings.TrimSpace(sc.RecoverCmd)
			var recoverArgs []string
			if sc.RecoverCmd != "" {
				recoverArgs, err = ParseScriptCmd(sc.RecoverCmd)
				if err != nil {
					return nil, fmt.Errorf("invalid recover_cmd for script monitor %q: %w", sc.Name, err)
				}
			}

			sc.Interval = clamp(sc.Interval, MinScriptInterval, MaxScriptInterval, DefaultScriptInterval)
			sc.CheckTimeout = clamp(sc.CheckTimeout, MinScriptCheckTimeout, MaxScriptCheckTimeout, DefaultScriptCheckTimeout)
			if sc.RecheckDelay <= 0 {
				sc.RecheckDelay = 0
			} else {
				sc.RecheckDelay = clamp(sc.RecheckDelay, 1, MaxScriptRecheckDelay, 1)
			}
			sc.RecoverTimeout = clamp(sc.RecoverTimeout, MinScriptRecoverTimeout, MaxScriptRecoverTimeout, DefaultScriptRecoverTimeout)
			sc.RecoverDelay = clamp(sc.RecoverDelay, 1, MaxScriptRecoverDelay, DefaultScriptRecoverDelay)
			if sc.RecoverCnt <= 0 {
				sc.RecoverCnt = 0
			} else {
				sc.RecoverCnt = clamp(sc.RecoverCnt, 1, MaxScriptRecoverCnt, 1)
			}

			sc.CheckArgs = checkArgs
			sc.RecoverArgs = recoverArgs
			scripts = append(scripts, sc)
		}
		cfg.ScriptMonit.Monitors = scripts
	}

	if cfg.HeartbeatMail != nil {
		hb := cfg.HeartbeatMail
		hb.IdleDays = clamp(hb.IdleDays, MinHeartbeatIdleDays, MaxHeartbeatIdleDays, DefaultHeartbeatIdleDays)
		hour, minute, normalized, err := parseSendTime(hb.SendTime)
		if err != nil {
			return nil, fmt.Errorf("invalid heartbeat_mail.send_time: %w", err)
		}
		hb.SendHour = hour
		hb.SendMinute = minute
		hb.SendTime = normalized
	}

	return cfg, nil
}

func parseSendTime(raw string) (hour, minute int, normalized string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		s = DefaultHeartbeatSendTime
	}
	parts := strings.Split(s, ":")
	if len(parts) != 2 || len(parts[0]) < 1 || len(parts[0]) > 2 || len(parts[1]) != 2 {
		return 0, 0, "", fmt.Errorf("expected HH:MM (24-hour format), got %q", raw)
	}
	for _, p := range parts {
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return 0, 0, "", fmt.Errorf("expected HH:MM (24-hour format), got %q", raw)
			}
		}
	}
	for i := 0; i < len(parts[0]); i++ {
		hour = hour*10 + int(parts[0][i]-'0')
	}
	minute = int(parts[1][0]-'0')*10 + int(parts[1][1]-'0')
	if hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, 0, "", fmt.Errorf("time out of range [00:00, 23:59], got %q", raw)
	}
	return hour, minute, fmt.Sprintf("%02d:%02d", hour, minute), nil
}

func defaultConfig() *Config {
	return &Config{
		BaseConfig: BaseConfig{
			Enable:         DefaultEnable,
			MachineUpdelay: DefaultMachineUpdelay,
			EnableNotify:   DefaultEnableNoti,
		},
		Log: LogConfig{Level: DefaultLogLevel, MaxSize: DefaultLogMaxSize, MaxNum: DefaultLogMaxNum},
	}
}

// // Memory monitor is disabled unless explicitly enabled; missing fields keep these defaults.
// func defaultMemConfig() *MemMonitConfig {
// 	return &MemMonitConfig{
// 		Enable:           false,
// 		WarnThreshold:    DefaultMemWarnThreshold,
// 		RecoverThreshold: DefaultMemRecoverThreshold,
// 		Interval:         DefaultMemInterval,
// 		RecheckInterval:  DefaultMemRecheckInterval,
// 		RecheckCnt:       DefaultMemRecheckCnt,
// 	}
// }
