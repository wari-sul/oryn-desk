package config

import "testing"

func TestLoadDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("LLM_BASE_URL", "")
	t.Setenv("LLM_MODEL", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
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
