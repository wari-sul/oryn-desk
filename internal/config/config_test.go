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
	if c.LLMBaseURL != "https://api.deepseek.com/v1" || c.LLMModel != "deepseek-chat" {
		t.Fatalf("llm defaults = %q %q", c.LLMBaseURL, c.LLMModel)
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
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":9091" || !c.CookieSecure || c.PreCheckinDefaultHrs != 12 || c.SyncPollInterval.String() != "5s" {
		t.Fatalf("overrides = %+v", c)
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
