package main

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/ai"
	"github.com/wari-sul/oryn-desk/internal/config"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/properties"
	syncsvc "github.com/wari-sul/oryn-desk/internal/sync"
	"github.com/wari-sul/oryn-desk/internal/web"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

// appServices holds the shared service graph for serve and worker.
type appServices struct {
	web.Deps
}

// newAIProvider selects the LLM provider. The fake provider is only for
// non-production environments without a key.
func newAIProvider(cfg config.Config) (ai.Provider, string, error) {
	if strings.TrimSpace(cfg.LLMAPIKey) == "" {
		if cfg.AppEnv == "production" {
			return nil, "", fmt.Errorf("LLM_API_KEY is required when APP_ENV=production")
		}
		return ai.NewFakeProvider(), "fake", nil
	}
	return ai.NewOpenAIProviderWithOptions(ai.OpenAIProviderOptions{
		BaseURL:         cfg.LLMBaseURL,
		APIKey:          cfg.LLMAPIKey,
		Model:           cfg.LLMModel,
		Thinking:        cfg.LLMThinking,
		ReasoningEffort: cfg.LLMReasoningEffort,
	}), cfg.LLMModel, nil
}

func buildServices(pool *pgxpool.Pool, cfg config.Config) (appServices, error) {
	registry := pms.NewRegistry(pms.NewMockAdapter())
	knowledgeSvc := knowledge.NewService(pool)
	syncSvc := syncsvc.NewService(pool, registry, knowledgeSvc)

	provider, model, err := newAIProvider(cfg)
	if err != nil {
		return appServices{}, err
	}
	engine := ai.NewEngine(pool, provider, model)

	messaging := workflow.NewMessagingService(pool, registry, knowledgeSvc, syncSvc, engine, cfg.MockWebhookSecret)
	propsSvc := properties.NewService(pool)
	deps := web.Deps{
		Config:    cfg,
		Pool:      pool,
		Auth:      web.NewDBAuthService(pool, 0),
		Props:     propsSvc,
		Sections:  knowledgeSvc,
		TestChat:  workflow.NewTestChatService(pool),
		PMS:       registry,
		Knowledge: knowledgeSvc,
		Sync:      syncSvc,
		AI:        engine,
		Messaging: messaging,
		Drafts:    workflow.NewDraftService(pool),
		Actions:   workflow.NewActionItemService(pool),
		Autopilot: workflow.NewAutopilotService(pool),
		Audit:     workflow.NewAuditService(pool),
		Inbox:     workflow.NewInboxService(pool),
		Reply:     workflow.NewReplyService(pool),
	}
	return appServices{Deps: deps}, nil
}
