# ORYN Desk

**ORYN Desk** is an AI guest-messaging and operations platform for short-term rental (STR) hosts and property managers, specializing the ORYN platform for the HostBuddy AI-style segment: guest communication connected to property-management systems (PMS), property-specific knowledge, guest journeys, and revenue-driving upsells.

## Product focus

- **AI guest messaging**: 24/7 replies in the host's voice, grounded in each property's details, house rules, SOPs, and local knowledge; smart human escalation when needed.
- **PMS-connected context**: pull listings, reservations, guest details, and real-time stay status from PMS integrations (e.g. Guesty, Hostaway, Hostfully, Hostify, Hospitable, Lodgify, Smoobu, Hostex, Beds24, OwnerRez, Zeevou, BookingSync, Resly, Tokeet).
- **Property knowledge base**: property forms, uploaded documents, listing data, and past answers; answers stay specific to each property.
- **Guest journeys**: scheduled and triggered messages across pre-arrival, check-in, mid-stay, and checkout.
- **Revenue-driving upsells**: early check-in, late checkout, gap nights, and extras offered at the right moment in the conversation.
- **Unified inbox and dashboard**: conversations, guests, properties, alerts, action items, guest sentiment, and templates in one place.
- **Multi-language support**: reply in the guest's language automatically.
- **MCP / API access**: let external AI assistants and tools query reservations, conversations, properties, and journeys with scoped permissions.

## Scope boundaries

- This is a dedicated STR vertical, not the social-commerce COD/order flow of ORYN core.
- Commerce/payment primitives are out of scope unless a specific STR need introduces them (e.g. upsell charges via a PMS or payment provider).
- Generic engine primitives may be copied with provenance from the sibling ORYN project (`oryn-core`) where they fit: tenant isolation, queueing, agent runtime, channel adapters. This repo owns the STR frame: PMS adapters, reservation/guest model, journeys, upsell logic, and host dashboard.

## Status

**Mock-PMS pilot release candidate** deployed on Coolify staging: https://oryn-desk.orpheusai.app

Implemented: real DB auth with argon2id, server-side sessions, CSRF and owner/manager/agent roles; forced RLS with tested tenant isolation; Mock PMS adapter with signed webhook ingestion and polling reconcile; per-property knowledge base; grounded AI drafts with deterministic fake and OpenAI-compatible providers; code-enforced hard escalations and access-window gate; claim-aware numeric/time/price/code guardrail; host inbox with edit/approve/reject/send, failed-send visibility, action items, autopilot toggle, settings, audit log, and sandbox eval; Tabler dashboard with persistent dark mode; PG19/pgvector Compose service with one-shot migrate as non-superuser owner and pinned runtime role; GitHub Actions static, race tests, e2e smoke, and GHCR image publishing.

PRC hardening added login rate limiting and Argon2 concurrency bounds, credential RBAC and redaction, trusted-proxy client IP handling, security headers/CSP/no-store, body and server timeouts, htmx 4 error handling and panic/500 logging, fail-closed production config validation with production seed refusal, required pinned image, tenant host tone inheritance, property knowledge uniqueness migration, webhook/sync conversation routing, pre-LLM hard escalation persistence, escalation-safe autopilot, and send-failure action items with retry.

Staging runs real DeepSeek (`deepseek-flash` with thinking mode enabled at `high` effort; `LLM_THINKING` / `LLM_REASONING_EFFORT` env controls) and passes the tightened live webhook -> draft -> approve/send -> escalation -> eval smoke. Before calling it production-ready: Hostaway adapter (P1), first-tenant onboarding/bootstrap path because production seed is refused, off-host `pg_dump` schedule plus executed restore drill, metrics emission (registered but not yet incremented), and expired-session cleanup. See `docs/DESIGN.md`, `docs/DEPLOY.md`, `docs/EVAL.md`, and `docs/EVIDENCE.md` for architecture, deployment, eval, and raw verification evidence.

## Quick start

```
cp .env.example .env
make up        # Postgres PG19 + pgvector on localhost:15439
make migrate
make seed
make run       # http://localhost:8080/healthz
make test
```

Deployment uses `deploy/compose.yml` on Coolify (see `docs/DEPLOY.md`).
