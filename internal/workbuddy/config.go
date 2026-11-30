package workbuddy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	DefaultAutoCheckinTime = "09:00"
	AutoCheckinJitter      = 3 * 3600 // +/- 3 hours in seconds
)
const ConfigPathEnv = "CPA_WORKBUDDY_CONFIG_PATH"

// PluginConfig holds plugin-level runtime settings configured under
// plugins.configs.cpa-workbuddy or the embedded control panel.
type PluginConfig struct {
	CNModelPrefix      bool     `json:"cn_model_prefix" yaml:"cn_model_prefix"`
	IntlModelPrefix    bool     `json:"intl_model_prefix" yaml:"intl_model_prefix"`
	AutoCheckinEnabled bool     `json:"auto_checkin_enabled" yaml:"auto_checkin_enabled"`
	AutoCheckinTime    string   `json:"auto_checkin_time" yaml:"auto_checkin_time"`
	AutoCheckinAuths   []string `json:"auto_checkin_auths" yaml:"auto_checkin_auths"`

	ChatGlobalConcurrency  int `json:"chat_global_concurrency" yaml:"chat_global_concurrency"`
	ChatAuthConcurrency    int `json:"chat_auth_concurrency" yaml:"chat_auth_concurrency"`
	ChatSessionConcurrency int `json:"chat_session_concurrency" yaml:"chat_session_concurrency"`
	ChatGlobalPerHour      int `json:"chat_global_per_hour" yaml:"chat_global_per_hour"`
	ChatAuthPerHour        int `json:"chat_auth_per_hour" yaml:"chat_auth_per_hour"`
	ChatSessionPerHour     int `json:"chat_session_per_hour" yaml:"chat_session_per_hour"`
	ChatGlobalPerMinute    int `json:"chat_global_per_minute" yaml:"chat_global_per_minute"`
	ChatAuthPerMinute      int `json:"chat_auth_per_minute" yaml:"chat_auth_per_minute"`
	LoginStartPerMinute    int `json:"login_start_per_minute" yaml:"login_start_per_minute"`
	LoginPollPerMinute     int `json:"login_poll_per_minute" yaml:"login_poll_per_minute"`
	LoginPollConcurrency   int `json:"login_poll_concurrency" yaml:"login_poll_concurrency"`
	LoginPollMinIntervalMS int `json:"login_poll_min_interval_ms" yaml:"login_poll_min_interval_ms"`
	AdmissionMaxKeys       int `json:"admission_max_keys" yaml:"admission_max_keys"`
}

// ConfigField describes a plugin configuration field exposed in plugin.register metadata.
type ConfigField struct {
	Name        string   `json:"Name"`
	Type        string   `json:"Type"`
	Default     any      `json:"Default,omitempty"`
	EnumValues  []string `json:"EnumValues,omitempty"`
	Description string   `json:"Description,omitempty"`
}

// DefaultPluginConfig returns the default WorkBuddy plugin configuration.
func DefaultPluginConfig() PluginConfig {
	return PluginConfig{
		CNModelPrefix:          true,
		IntlModelPrefix:        true,
		AutoCheckinEnabled:     false,
		AutoCheckinTime:        DefaultAutoCheckinTime,
		ChatGlobalConcurrency:  8,
		ChatAuthConcurrency:    2,
		ChatSessionConcurrency: 1,
		ChatGlobalPerHour:      240,
		ChatAuthPerHour:        60,
		ChatSessionPerHour:     12,
		ChatGlobalPerMinute:    32,
		ChatAuthPerMinute:      8,
		LoginStartPerMinute:    12,
		LoginPollPerMinute:     120,
		LoginPollConcurrency:   4,
		LoginPollMinIntervalMS: 2000,
		AdmissionMaxKeys:       4096,
	}
}

// ConfigFields returns CPA Metadata.ConfigFields descriptors for management UIs.
func ConfigFields() []ConfigField {
	return []ConfigField{
		{
			Name:        "cn_model_prefix",
			Type:        "boolean",
			Default:     true,
			Description: "Prefix domestic WorkBuddy (CN) model IDs with wb/",
		},
		{
			Name:        "intl_model_prefix",
			Type:        "boolean",
			Default:     true,
			Description: "Prefix international WorkBuddy AI model IDs with wb-ai/",
		},
		{
			Name:        "auto_checkin_enabled",
			Type:        "boolean",
			Default:     false,
			Description: "Enable daily scheduled check-in (CN) and growth bonus report (Global) for auto_checkin_auths; off by default",
		},
		{
			Name:        "auto_checkin_time",
			Type:        "string",
			Default:     DefaultAutoCheckinTime,
			Description: "Daily anchor (HH:MM host local time); accounts run at staggered random times within +/-3h",
		},
	}
}

// AllConfigFields includes the admission controls exposed by the plugin panel.
// They are deliberately absent from the host-facing Metadata.ConfigFields so
// the registration contract stays unchanged for older CPA builds.
func AllConfigFields() []ConfigField {
	fields := ConfigFields()
	return append(fields,
		ConfigField{Name: "auto_checkin_auths", Type: "string", Description: "Explicit auth_index list allowed for daily automatic writes; empty pauses automatic scheduling"},
		ConfigField{Name: "chat_global_concurrency", Type: "number", Default: 8, Description: "Maximum concurrent chats per plugin instance"},
		ConfigField{Name: "chat_auth_concurrency", Type: "number", Default: 2, Description: "Maximum concurrent chats per account"},
		ConfigField{Name: "chat_global_per_hour", Type: "number", Default: 240, Description: "Hourly chat admission budget per instance"},
		ConfigField{Name: "chat_auth_per_hour", Type: "number", Default: 60, Description: "Hourly chat admission budget per account"},
		ConfigField{Name: "chat_global_per_minute", Type: "number", Default: 32, Description: "Per-minute chat admission budget per instance"},
		ConfigField{Name: "chat_auth_per_minute", Type: "number", Default: 8, Description: "Per-minute chat admission budget per account"},
		ConfigField{Name: "login_start_per_minute", Type: "number", Default: 12, Description: "Browser login starts per minute per instance"},
		ConfigField{Name: "login_poll_per_minute", Type: "number", Default: 120, Description: "Browser login polls per minute per instance"},
		ConfigField{Name: "login_poll_concurrency", Type: "number", Default: 4, Description: "Maximum concurrent browser login polls per instance"},
		ConfigField{Name: "login_poll_min_interval_ms", Type: "number", Default: 2000, Description: "Minimum interval between polls of one login session"},
	)
}

// ParseConfigYAML parses plugin YAML configuration onto DefaultPluginConfig.
func ParseConfigYAML(raw []byte) (PluginConfig, error) {
	cfg := DefaultPluginConfig()
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return cfg, nil
	}
	if err := yaml.Unmarshal(trimmed, &cfg); err != nil {
		return PluginConfig{}, failure("invalid_config", fmt.Sprintf("invalid WorkBuddy plugin config YAML: %v", err), 400)
	}
	return normalizeConfig(cfg)
}

func normalizeConfig(cfg PluginConfig) (PluginConfig, error) {
	anchor := strings.TrimSpace(cfg.AutoCheckinTime)
	if anchor == "" {
		anchor = DefaultAutoCheckinTime
	}
	hour, minute, err := parseClockHHMM(anchor)
	if err != nil {
		return PluginConfig{}, err
	}
	cfg.AutoCheckinTime = fmt.Sprintf("%02d:%02d", hour, minute)
	if len(cfg.AutoCheckinAuths) > 100 {
		return PluginConfig{}, failure("invalid_config", "auto_checkin_auths must contain at most 100 accounts", 400)
	}
	seenAuths := make(map[string]struct{}, len(cfg.AutoCheckinAuths))
	var auths []string
	for _, raw := range cfg.AutoCheckinAuths {
		auth := strings.TrimSpace(raw)
		if auth == "" {
			continue
		}
		if len(auth) > 256 || strings.ContainsAny(auth, "\r\n\x00") {
			return PluginConfig{}, failure("invalid_config", "auto_checkin_auths contains an invalid account reference", 400)
		}
		if _, exists := seenAuths[auth]; exists {
			continue
		}
		seenAuths[auth] = struct{}{}
		auths = append(auths, auth)
	}
	cfg.AutoCheckinAuths = auths
	for _, field := range []struct {
		name     string
		value    int
		min, max int
	}{
		{"chat_global_concurrency", cfg.ChatGlobalConcurrency, 1, 64},
		{"chat_auth_concurrency", cfg.ChatAuthConcurrency, 1, 8},
		{"chat_session_concurrency", cfg.ChatSessionConcurrency, 1, 2},
		{"chat_global_per_hour", cfg.ChatGlobalPerHour, 1, 3600},
		{"chat_auth_per_hour", cfg.ChatAuthPerHour, 1, 600},
		{"chat_session_per_hour", cfg.ChatSessionPerHour, 1, 120},
		{"chat_global_per_minute", cfg.ChatGlobalPerMinute, 1, 120},
		{"chat_auth_per_minute", cfg.ChatAuthPerMinute, 1, 32},
		{"login_start_per_minute", cfg.LoginStartPerMinute, 1, 60},
		{"login_poll_per_minute", cfg.LoginPollPerMinute, 1, 600},
		{"login_poll_concurrency", cfg.LoginPollConcurrency, 1, 16},
		{"login_poll_min_interval_ms", cfg.LoginPollMinIntervalMS, 1000, 10000},
		{"admission_max_keys", cfg.AdmissionMaxKeys, 256, 65536},
	} {
		if field.value < field.min || field.value > field.max {
			return PluginConfig{}, failure("invalid_config", fmt.Sprintf("%s must be between %d and %d", field.name, field.min, field.max), 400)
		}
	}
	if cfg.ChatSessionConcurrency > cfg.ChatAuthConcurrency || cfg.ChatAuthConcurrency > cfg.ChatGlobalConcurrency {
		return PluginConfig{}, failure("invalid_config", "chat concurrency must satisfy session <= account <= instance", 400)
	}
	if cfg.ChatSessionPerHour > cfg.ChatAuthPerHour || cfg.ChatAuthPerHour > cfg.ChatGlobalPerHour {
		return PluginConfig{}, failure("invalid_config", "chat hourly budget must satisfy session <= account <= instance", 400)
	}
	return cfg, nil
}

// Config returns the active WorkBuddy plugin configuration.
func (s *Service) Config() PluginConfig {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	cfg := s.cfg
	cfg.AutoCheckinAuths = slices.Clone(cfg.AutoCheckinAuths)
	return cfg
}

// DefaultConfigPath returns the standalone JSON config file path.
func DefaultConfigPath() string {
	if override := strings.TrimSpace(os.Getenv(ConfigPathEnv)); override != "" {
		return override
	}
	if testing.Testing() {
		return ""
	}
	return filepath.Join("data", "cpa-workbuddy", "config.json")
}

// ConfigPath returns the active standalone JSON config file path.
func (s *Service) ConfigPath() string {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.configPath
}

// SetConfigPath updates the standalone JSON config file path and loads it if present.
func (s *Service) SetConfigPath(path string) error {
	trimmed := strings.TrimSpace(path)
	s.cfgMu.Lock()
	s.configPath = trimmed
	s.cfgMu.Unlock()
	if trimmed == "" {
		return nil
	}
	loaded, ok, err := loadConfigFromFile(trimmed)
	if err != nil {
		return err
	}
	if ok {
		s.cfgMu.Lock()
		s.cfg = loaded
		s.cfgMu.Unlock()
		s.wakeScheduler()
	}
	return nil
}

// Reconfigure parses plugin YAML from CPA and updates active settings.
// If a standalone JSON config file exists, its values take precedence.
func (s *Service) Reconfigure(configYAML []byte) error {
	cfg, err := ParseConfigYAML(configYAML)
	if err != nil {
		return err
	}
	normalized, err := normalizeConfig(cfg)
	if err != nil {
		return err
	}
	path := s.ConfigPath()
	if path != "" {
		if loaded, ok, loadErr := loadConfigFromFile(path); loadErr != nil {
			return loadErr
		} else if ok {
			normalized = loaded
		}
	}
	s.cfgMu.Lock()
	s.cfg = normalized
	s.cfgMu.Unlock()
	s.wakeScheduler()
	return nil
}

// UpdateConfig validates, persists to the standalone JSON config file,
// applies new plugin configuration, and wakes the scheduler.
func (s *Service) UpdateConfig(cfg PluginConfig) error {
	normalized, err := normalizeConfig(cfg)
	if err != nil {
		return err
	}
	path := s.ConfigPath()
	if path != "" {
		if err := saveConfigToFile(path, normalized); err != nil {
			return err
		}
	}
	s.cfgMu.Lock()
	s.cfg = normalized
	s.cfgMu.Unlock()
	s.wakeScheduler()
	return nil
}

func loadConfigFromFile(path string) (PluginConfig, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return PluginConfig{}, false, nil
		}
		return PluginConfig{}, false, err
	}
	cfg := DefaultPluginConfig()
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return PluginConfig{}, false, err
		}
	}
	normalized, err := normalizeConfig(cfg)
	if err != nil {
		return PluginConfig{}, false, err
	}
	return normalized, true, nil
}

func saveConfigToFile(path string, cfg PluginConfig) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".config-*.json.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (s *Service) modelPrefixEnabled(siteID string) bool {
	cfg := s.Config()
	switch siteID {
	case "workbuddy":
		return cfg.CNModelPrefix
	case "workbuddy-ai":
		return cfg.IntlModelPrefix
	default:
		return true
	}
}

func parseClockHHMM(value string) (int, int, error) {
	parts := strings.Split(value, ":")
	if len(parts) != 2 || len(parts[0]) < 1 || len(parts[0]) > 2 || len(parts[1]) != 2 {
		return 0, 0, failure("invalid_config", "auto_checkin_time must use 24-hour HH:MM format", 400)
	}
	hour, errH := strconv.Atoi(parts[0])
	minute, errM := strconv.Atoi(parts[1])
	if errH != nil || errM != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, 0, failure("invalid_config", "auto_checkin_time must be a valid 24-hour time between 00:00 and 23:59", 400)
	}
	return hour, minute, nil
}
