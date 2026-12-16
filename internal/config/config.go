package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds environment-based settings.
type Config struct {
	AppEnv               string
	DatabaseURL          string
	HTTPAddr             string
	MetricsAddr          string
	CookieSecure         bool
	MockPMSEnabled       bool
	MockWebhookSecret    string
	PMSCredentialKey     string
	LLMBaseURL           string
	LLMAPIKey            string
	LLMModel             string
	LLMThinking          string
	LLMReasoningEffort   string
	DemoOwnerEmail       string
	DemoOwnerPassword    string
	WorkerID             string
	PreCheckinDefaultHrs int
	SyncPollInterval     time.Duration
}

// Load reads config from the environment.
func Load() (Config, error) {
	c := Config{
		AppEnv:               strings.ToLower(env("APP_ENV", "staging")),
		DatabaseURL:          env("DATABASE_URL", ""),
		HTTPAddr:             env("HTTP_ADDR", ":8080"),
		MetricsAddr:          env("METRICS_ADDR", "127.0.0.1:9090"),
		CookieSecure:         envBool("COOKIE_SECURE", false),
		MockPMSEnabled:       envBool("MOCK_PMS_ENABLED", true),
		MockWebhookSecret:    env("MOCK_WEBHOOK_SECRET", ""),
		PMSCredentialKey:     env("PMS_CREDENTIAL_KEY", ""),
		LLMBaseURL:           strings.TrimRight(env("LLM_BASE_URL", "https://api.deepseek.com"), "/"),
		LLMAPIKey:            env("LLM_API_KEY", ""),
		LLMModel:             env("LLM_MODEL", "deepseek-flash"),
		LLMThinking:          strings.ToLower(strings.TrimSpace(env("LLM_THINKING", ""))),
		LLMReasoningEffort:   strings.ToLower(strings.TrimSpace(env("LLM_REASONING_EFFORT", ""))),
		DemoOwnerEmail:       env("DEMO_OWNER_EMAIL", "owner@demo.oryn.local"),
		DemoOwnerPassword:    env("DEMO_OWNER_PASSWORD", ""),
		WorkerID:             env("WORKER_ID", "worker-1"),
		PreCheckinDefaultHrs: 24,
		SyncPollInterval:     60 * time.Second,
	}
	if v := strings.TrimSpace(os.Getenv("PRE_CHECKIN_DEFAULT_HOURS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return Config{}, fmt.Errorf("config: PRE_CHECKIN_DEFAULT_HOURS must be a non-negative integer")
		}
		c.PreCheckinDefaultHrs = n
	}
	if v := strings.TrimSpace(os.Getenv("SYNC_POLL_INTERVAL")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("config: SYNC_POLL_INTERVAL must be a positive duration")
		}
		c.SyncPollInterval = d
	}
	switch c.LLMThinking {
	case "", "enabled", "disabled":
	default:
		return Config{}, fmt.Errorf("config: LLM_THINKING must be empty, enabled, or disabled, got %q", c.LLMThinking)
	}
	switch c.LLMReasoningEffort {
	case "", "low", "high", "max":
	default:
		return Config{}, fmt.Errorf("config: LLM_REASONING_EFFORT must be empty, low, high, or max, got %q", c.LLMReasoningEffort)
	}
	if c.AppEnv == "production" {
		if c.LLMAPIKey == "" {
			return Config{}, fmt.Errorf("config: LLM_API_KEY is required when APP_ENV=production")
		}
		if !c.CookieSecure {
			return Config{}, fmt.Errorf("config: COOKIE_SECURE must be true when APP_ENV=production")
		}
		if c.MockPMSEnabled {
			return Config{}, fmt.Errorf("config: MOCK_PMS_ENABLED must be false when APP_ENV=production")
		}
	}
	return c, nil
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}
