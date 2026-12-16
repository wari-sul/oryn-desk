package main

import (
	"testing"

	"github.com/wari-sul/oryn-desk/internal/config"
)

func TestNewAIProviderRejectsFakeProviderInProduction(t *testing.T) {
	if _, _, err := newAIProvider(config.Config{AppEnv: "production"}); err == nil {
		t.Fatal("newAIProvider in production without a key succeeded, want error")
	}
}

func TestNewAIProviderUsesFakeProviderOutsideProduction(t *testing.T) {
	for _, appEnv := range []string{"", "staging", "local", "test"} {
		t.Run(appEnv, func(t *testing.T) {
			provider, model, err := newAIProvider(config.Config{AppEnv: appEnv})
			if err != nil {
				t.Fatal(err)
			}
			if provider == nil || model != "fake" {
				t.Fatalf("provider = %v model = %q, want fake provider", provider, model)
			}
		})
	}
}
