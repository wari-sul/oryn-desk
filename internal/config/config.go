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
