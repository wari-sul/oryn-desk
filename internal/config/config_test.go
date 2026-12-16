package config

import (
	"strings"
	"testing"
)

func TestLoadDefaults(t *testing.T) {
	t.Setenv("APP_ENV", "")
	t.Setenv("DATABASE_URL", "")
	t.Setenv("LLM_BASE_URL", "")
	t.Setenv("LLM_MODEL", "")
	t.Setenv("LLM_API_KEY", "")
	t.Setenv("COOKIE_SECURE", "")
	t.Setenv("MOCK_PMS_ENABLED", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.AppEnv != "staging" {
		t.Fatalf("AppEnv = %q, want staging", c.AppEnv)
	}
	if c.HTTPAddr != ":8080" || c.MetricsAddr != "127.0.0.1:9090" {
		t.Fatalf("addrs = %q %q", c.HTTPAddr, c.MetricsAddr)
	}
	if c.LLMBaseURL != "https://api.deepseek.com" || c.LLMModel != "deepseek-flash" {
		t.Fatalf("llm defaults = %q %q", c.LLMBaseURL, c.LLMModel)
	}
	if c.LLMThinking != "" || c.LLMReasoningEffort != "" {
		t.Fatalf("llm thinking defaults = %q %q, want empty", c.LLMThinking, c.LLMReasoningEffort)
	}
	if !c.MockPMSEnabled || c.CookieSecure {
		t.Fatalf("bools mock=%v secure=%v", c.MockPMSEnabled, c.CookieSecure)
	}
}

func TestLoadOverrides(t *testing.T) {
	t.Setenv("APP_ENV", " Staging ")
	t.Setenv("HTTP_ADDR", ":9091")
	t.Setenv("COOKIE_SECURE", "true")
	t.Setenv("PRE_CHECKIN_DEFAULT_HOURS", "12")
	t.Setenv("SYNC_POLL_INTERVAL", "5s")
	t.Setenv("LLM_THINKING", " Enabled ")
	t.Setenv("LLM_REASONING_EFFORT", " MAX ")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.AppEnv != "staging" {
		t.Fatalf("AppEnv = %q, want staging", c.AppEnv)
	}
	if c.HTTPAddr != ":9091" || !c.CookieSecure || c.PreCheckinDefaultHrs != 12 || c.SyncPollInterval.String() != "5s" {
		t.Fatalf("overrides = %+v", c)
	}
	if c.LLMThinking != "enabled" || c.LLMReasoningEffort != "max" {
		t.Fatalf("llm thinking overrides = %q %q", c.LLMThinking, c.LLMReasoningEffort)
	}
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PRE_CHECKIN_DEFAULT_HOURS", "-1")
	if _, err := Load(); err == nil {
		t.Fatal("want error for negative hours")
	}
	t.Setenv("PRE_CHECKIN_DEFAULT_HOURS", "24")
	t.Setenv("SYNC_POLL_INTERVAL", "nope")
	if _, err := Load(); err == nil {
		t.Fatal("want error for bad duration")
	}
}

func TestLoadLLMControlsValidation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		thinking string
		effort   string
		wantErr  bool
	}{
		{"empty", "", "", false},
		{"enabled high", "enabled", "high", false},
		{"disabled low", "disabled", "low", false},
		{"max effort", "enabled", "max", false},
		{"invalid thinking", "sometimes", "", true},
		{"invalid effort", "", "medium", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APP_ENV", "")
			t.Setenv("LLM_THINKING", tc.thinking)
			t.Setenv("LLM_REASONING_EFFORT", tc.effort)
			_, err := Load()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Load() err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestLoadProductionGuards(t *testing.T) {
	set := func(t *testing.T, overrides map[string]string) {
		t.Helper()
		for k, v := range map[string]string{
			"APP_ENV":          "production",
			"LLM_API_KEY":      "sk-test",
			"COOKIE_SECURE":    "true",
			"MOCK_PMS_ENABLED": "false",
		} {
			t.Setenv(k, v)
		}
		for k, v := range overrides {
			t.Setenv(k, v)
		}
	}

	t.Run("valid production", func(t *testing.T) {
		set(t, nil)
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.AppEnv != "production" {
			t.Fatalf("AppEnv = %q, want production", c.AppEnv)
		}
	})

	for _, tc := range []struct {
		name    string
		key     string
		value   string
		wantErr string
	}{
		{"missing llm key", "LLM_API_KEY", "", "LLM_API_KEY"},
		{"insecure cookie", "COOKIE_SECURE", "false", "COOKIE_SECURE"},
		{"mock pms enabled", "MOCK_PMS_ENABLED", "true", "MOCK_PMS_ENABLED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set(t, map[string]string{tc.key: tc.value})
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Load() err = %v, want error mentioning %s", err, tc.wantErr)
			}
		})
	}
}
