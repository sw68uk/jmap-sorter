package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultListenAddr          = ":8080"
	DefaultDataDir             = "/data"
	DefaultScanInterval        = 5 * time.Minute
	DefaultEventSourceDebounce = 3 * time.Second
	DefaultBatchSizeFallback   = 200
	DefaultBatchPause          = 50 * time.Millisecond
	DefaultHistoryLimit        = 200
)

type Config struct {
	JMAPSessionURL      string
	JMAPBearerToken     string
	JMAPUsername        string
	JMAPAppPassword     string
	JMAPAccountID       string
	ListenAddr          string
	CookieSecure        bool
	DataDir             string
	ScanInterval        time.Duration
	JMAPEventSource     bool
	EventSourceDebounce time.Duration
	BatchSize           int
	BatchSizeConfigured bool
	BatchPause          time.Duration
	AllowedTargets        []string
	HistoryLimit          int
	HistoryIncludeSubject bool
	DryRun                bool
}

type Overrides struct {
	DataDir string
	DryRun  bool
	// AllowIncomplete permits starting the Web server without JMAP env vars so onboarding can complete setup.
	AllowIncomplete bool
}

func (c Config) HasJMAP() bool {
	if c.JMAPSessionURL == "" {
		return false
	}
	return c.JMAPBearerToken != "" || (c.JMAPUsername != "" && c.JMAPAppPassword != "")
}

func Load(overrides Overrides) (Config, error) {
	cfg := Config{
		JMAPSessionURL:      strings.TrimSpace(os.Getenv("JMAP_SESSION_URL")),
		JMAPBearerToken:     strings.TrimSpace(os.Getenv("JMAP_BEARER_TOKEN")),
		JMAPUsername:        strings.TrimSpace(os.Getenv("JMAP_USERNAME")),
		JMAPAppPassword:     os.Getenv("JMAP_APP_PASSWORD"),
		JMAPAccountID:       strings.TrimSpace(os.Getenv("JMAP_ACCOUNT_ID")),
		ListenAddr:          defaultString(os.Getenv("LISTEN_ADDR"), DefaultListenAddr),
		DataDir:             defaultString(os.Getenv("DATA_DIR"), DefaultDataDir),
		ScanInterval:        DefaultScanInterval,
		JMAPEventSource:     true,
		EventSourceDebounce: DefaultEventSourceDebounce,
		BatchSize:             DefaultBatchSizeFallback,
		BatchPause:            DefaultBatchPause,
		HistoryLimit:          DefaultHistoryLimit,
		HistoryIncludeSubject: true,
	}

	if overrides.DataDir != "" {
		cfg.DataDir = overrides.DataDir
	}

	if cfg.JMAPSessionURL != "" || !overrides.AllowIncomplete {
		if err := ValidateSessionURL(cfg.JMAPSessionURL); err != nil {
			return Config{}, err
		}
	}

	if !overrides.AllowIncomplete {
		if cfg.JMAPBearerToken == "" && (cfg.JMAPUsername == "" || cfg.JMAPAppPassword == "") {
			return Config{}, errors.New("authentication required: set JMAP_BEARER_TOKEN or both JMAP_USERNAME and JMAP_APP_PASSWORD")
		}
	}

	var err error
	if cfg.CookieSecure, err = parseBoolEnv("COOKIE_SECURE", false); err != nil {
		return Config{}, err
	}
	if cfg.JMAPEventSource, err = parseBoolEnv("JMAP_EVENTSOURCE", true); err != nil {
		return Config{}, err
	}
	if cfg.DryRun, err = parseBoolEnv("DRY_RUN", false); err != nil {
		return Config{}, err
	}
	if cfg.HistoryIncludeSubject, err = parseBoolEnv("HISTORY_INCLUDE_SUBJECT", true); err != nil {
		return Config{}, err
	}
	if overrides.DryRun {
		cfg.DryRun = true
	}

	if v := strings.TrimSpace(os.Getenv("SCAN_INTERVAL")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("invalid SCAN_INTERVAL %q: must be a positive duration", v)
		}
		cfg.ScanInterval = d
	}

	if v := strings.TrimSpace(os.Getenv("EVENTSOURCE_DEBOUNCE")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return Config{}, fmt.Errorf("invalid EVENTSOURCE_DEBOUNCE %q: must be a non-negative duration", v)
		}
		cfg.EventSourceDebounce = d
	}

	if v := strings.TrimSpace(os.Getenv("BATCH_SIZE")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return Config{}, fmt.Errorf("invalid BATCH_SIZE %q: must be a positive integer", v)
		}
		cfg.BatchSize = n
		cfg.BatchSizeConfigured = true
	}

	if v := strings.TrimSpace(os.Getenv("BATCH_PAUSE_MS")); v != "" {
		ms, err := strconv.Atoi(v)
		if err != nil || ms < 0 {
			return Config{}, fmt.Errorf("invalid BATCH_PAUSE_MS %q: must be a non-negative integer", v)
		}
		cfg.BatchPause = time.Duration(ms) * time.Millisecond
	}

	if v := strings.TrimSpace(os.Getenv("HISTORY_LIMIT")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > 10000 {
			return Config{}, fmt.Errorf("invalid HISTORY_LIMIT %q: must be between 1 and 10000", v)
		}
		cfg.HistoryLimit = n
	}

	if v := strings.TrimSpace(os.Getenv("ALLOWED_TARGETS")); v != "" {
		targets, err := ParseAllowedTargetsList(strings.Split(v, ","))
		if err != nil {
			return Config{}, err
		}
		cfg.AllowedTargets = targets
	}

	return cfg, nil
}

func ValidateSessionURL(raw string) error {
	if raw == "" {
		return errors.New("JMAP_SESSION_URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid JMAP_SESSION_URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("invalid JMAP_SESSION_URL scheme %q: must be http or https", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("invalid JMAP_SESSION_URL: host is required")
	}
	return nil
}

func ParseAllowedTargetsList(items []string) ([]string, error) {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, p := range items {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		p = strings.TrimPrefix(p, "Archive/")
		if err := validateRelativeTarget(p); err != nil {
			return nil, fmt.Errorf("invalid ALLOWED_TARGETS entry %q: %w", p, err)
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out, nil
}

func parseBoolEnv(name string, defaultVal bool) (bool, error) {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return defaultVal, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("invalid %s %q: must be a boolean", name, v)
	}
	return b, nil
}

func validateRelativeTarget(rel string) error {
	if rel == "" {
		return errors.New("empty path")
	}
	if strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") {
		return errors.New("must not start or end with /")
	}
	if strings.ContainsRune(rel, '\\') {
		return errors.New("must not contain backslashes")
	}
	for _, r := range rel {
		if r < 0x20 || r == 0x7f {
			return errors.New("must not contain control characters")
		}
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return errors.New("must not contain empty, '.' or '..' segments")
		}
	}
	return nil
}

func defaultString(val, fallback string) string {
	val = strings.TrimSpace(val)
	if val == "" {
		return fallback
	}
	return val
}
