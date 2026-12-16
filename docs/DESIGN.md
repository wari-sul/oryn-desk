# ORYN Desk design

Status: mock-PMS pilot release candidate implemented and deployed on Coolify staging (`https://oryn-desk.orpheusai.app`). See `docs/EVIDENCE.md` for verification evidence and `docs/DEPLOY.md` for operations.

## Scope

AI guest messaging and operations for short-term rental hosts and property managers: PMS-connected context, per-property knowledge, grounded AI drafts with human approval or per-property autopilot, hard escalations enforced in code, and a host dashboard (inbox, properties, action items, settings, sandbox).

Out of scope for the MVP: journeys and scheduled messages, upsells, payments, multiple real PMSs beyond the mock (Hostaway is P1), MCP/API access, WhatsApp, metering.

## Architecture

One Go binary (`cmd/oryn-desk`) with subcommands `serve`, `worker`, `migrate`, `seed`, `healthcheck`. One Docker image (multi-stage, distroless nonroot runtime) deployed on Coolify with Compose: `postgres` (PG19 + pgvector, no public ports), one-shot `migrate`, `serve`, `worker`.

- `internal/store`: pgx pool fenced to `oryn_desk_app`, `WithTenant` transaction scoping, goose migrations, demo seed, and tenant-scoped query helpers (`internal/store/queries.go`: list/get properties, update property access fields, tenant settings and host tone, list integrations).
- `internal/queue`: Postgres-backed job queue. Claims go through the `desk_claim_jobs` SECURITY DEFINER function (keyset-cursor locking, SKIP LOCKED, fencing token per claim). Handlers run inside a tenant-scoped savepoint of a row-locked transaction; completion, failure with backoff, snooze (attempt refunded), and permanent dead-letter are written in the same transaction, with a fresh-transaction fallback.
- `internal/events`: canonical enums (roles, job kinds, escalation categories, statuses) and a compact stdlib Prometheus text registry served on the internal metrics address only.
- `internal/config`: environment-only configuration.

## Data model and tenancy

Every tenant table has `tenant_id uuid NOT NULL`, RLS enabled and forced, a single `tenant_isolation` policy on `nullif(current_setting('app.tenant_id', true), '')::uuid`, `UNIQUE (tenant_id, id)` on parents, and composite foreign keys `(tenant_id, parent_id)` so cross-tenant links are impossible at the schema level.

Tables: `tenants`, `users` (non-tenant, zero app grants), `memberships`, `sessions`, `integrations`, `properties`, `property_knowledge` (one row per tenant, property, and source), `guests`, `reservations`, `conversations` (booking `channel` plus explicit `in_app_only` delivery marker), `messages`, `drafts`, `action_items`, `ai_turns` (append-only for the app role), `audit_log` (append-only), `test_chat_links` (hashed guest access codes), `jobs`.

Cross-tenant access goes only through seven narrow SECURITY DEFINER functions owned by `oryn_desk_system` (`BYPASSRLS`, pinned `search_path`, EXECUTE revoked from PUBLIC): auth user/membership/session lookup, tenant member listing, integration resolution and active listing, and job claiming.

Roles: `oryn_desk_app` (NOLOGIN NOSUPERUSER NOBYPASSRLS, all app queries run as it via SET ROLE) and `oryn_desk_system` (NOLOGIN NOSUPERUSER BYPASSRLS, definer owner). Login roles: `oryn_desk_owner` (NOSUPERUSER NOBYPASSRLS NOCREATEROLE NOCREATEDB, member of app and system, used by the one-shot `migrate` service via `MIGRATE_DATABASE_URL`) and `oryn_desk_runtime` (member of app only, used by `serve` and `worker`). The vector extension and all four roles are created by `deploy/init-roles.sh` at first Postgres init (superuser bootstrap; passwords from `ORYN_DESK_OWNER_PASSWORD` / `ORYN_DESK_RUNTIME_PASSWORD` env, placeholder defaults must be changed), never in migrations, so migrations run cleanly as a non-superuser owner. Changing a role password after first init requires `ALTER ROLE ... PASSWORD` on the live database; the init script does not rerun.

## Demo seed and evaluation

`store.Seed` loads an idempotent demo graph with fixed UUIDs: tenant A Harborlight Stays (owner, manager, and agent memberships; mock integration; Sunny Loft with autopilot off and Marina Penthouse with autopilot on; form, free-text, and PMS-import knowledge for Sunny Loft; English and Spanish guests; one confirmed reservation inside the 24h pre-check-in window, one confirmed reservation about 14 days out, and one inquiry; English and Spanish threads; an open `checkin_prep` action item) and tenant B Alpine Ridge Rentals (owner membership plus its own integration, property, guest, reservation, conversation, and message). The inside-window and outside-window reservations exercise the access rule end to end. Seeding is `ON CONFLICT DO NOTHING` under `ScopeTenant`, so it is safe for the non-superuser owner under FORCE RLS. `Seed` refuses to run when `APP_ENV=production`, because the fixture contains known demo credentials and access codes. Tenant `settings` JSON carries the default `host_tone`; a non-empty property `host_tone` overrides it per property, and an empty property tone inherits the tenant default. Eval scenarios and expected guardrail, escalation, and access-window decisions live in `docs/EVAL.md`.

## Frozen interfaces (L0)

Contracts live in `interfaces.go`/`types.go` files; minimal stubs live in `stub.go` and are replaced by owning lanes without changing contracts:

- `internal/pms`: `PMSAdapter`, `CredentialCipher`, `Registry`, message/reservation/property types, `VerifyWebhook`/`ParseWebhook`. Mock-first; Hostaway is P1.
- `internal/knowledge`: `Service` (GetBundle, UpsertForm, UpsertFreeText, ImportFromPMS, AssembleContext) and `PropertyContext` with explicit access fields gated by `AccessEligible`.
- `internal/sync`: `Service` (SyncIntegration, ReconcileAll), `SyncReport`. Note: the package name is `sync`, so import both this and stdlib `sync` with an alias where needed.
- `internal/ai`: `Provider` (OpenAI-compatible, DeepSeek defaults, optional `LLM_THINKING` / `LLM_REASONING_EFFORT` plus `reasoning_content` round-trip for thinking-mode tool calls), `Engine` (RunTurn, RunEval), `GuardrailResult`, tool types. The LLM never sets state directly; tools are allowlisted and executed server-side.
- `internal/workflow`: `MessagingService`, `DraftService`, `ActionItemService`, `AutopilotService`, `AuditService`, `InboxService`, and dashboard view types.
- `internal/web`: `Principal`, `PrincipalFromContext`/`WithPrincipal`, `AuthService`, `Server` (`/healthz`, internal `/metrics`, authenticated dashboard routes, CSRF middleware, Tabler/HTMX assets). HTMX 4 templates carry `hx-headers:inherited` on `<body>` and use `htmx:after:request` / `htmx:after:swap`.
- `cmd/oryn-desk/wire.go`: shared service graph for both `serve` and `worker` (Mock PMS registry, knowledge, sync, AI engine with fake or OpenAI-compatible provider, messaging, drafts, actions, autopilot, audit, inbox, DB auth). The worker consumes all frozen job kinds and polls active integrations at `SYNC_POLL_INTERVAL`.

## AI and safety policy

- Facts come from code, property knowledge, and reservation data only. Door codes, Wi-Fi credentials, and access details are released only for confirmed reservations inside the configured pre-check-in window (`PropertyContext.AccessEligible`).
- Hard escalation categories (`complaint`, `damage`, `refund`, `safety`, `access_problem`) are enforced in code, not only in prompts.
- A guardrail blocks ungrounded numeric, time, price, and code claims.
- Booking channel reaches the prompt (`Booked via: Airbnb`). Channel-specific cancellation or fee knowledge applies only to the matching channel; unknown or unlisted channels defer to host confirmation. Access rules are unchanged.
- Identity rules: the assistant introduces itself only as the host's automated assistant, never claims to be human, never names or denies an AI model or vendor, and declines unrelated requests. Host reply instructions cannot override identity, safety, access, escalation, or grounding rules.
- Replies respect the guest language; every turn is logged to `ai_turns`.
- Test-chat conversations carry a booking channel but are marked `in_app_only`, so approved replies mark sent in app and never call an external provider.

## Auth (L1)

Real users with argon2id password hashes (`store.HashPassword`), server-side sessions hashed at rest, HttpOnly SameSite cookies, CSRF on cookie-authenticated writes, roles `owner|manager|agent` enforced server-side, `is_platform_admin` flag. No shared admin token. Demo owner is seeded from env, never hardcoded for production.

## Deployment and operations

- Coolify staging: project ORYN, environment production, service `oryn-desk` (`ckbpvhp8pqm6d2l98msmvzdk`) on `orp-rp-01`, domain `https://oryn-desk.orpheusai.app`, image `ghcr.io/wari-sul/oryn-desk:sha-1352bb8`. Live source Compose matches `deploy/compose.yml`.
- Coolify Compose (`deploy/compose.yml`): build once, push to GHCR by git SHA in CI, run `migrate` as a one-shot, then `serve` and `worker` from the same image. `stop_grace_period: 90s`, `restart: unless-stopped` on postgres/serve/worker, and json-file log rotation on both app services. Postgres is never published.
- Runtime DB roles are non-superuser: `oryn_desk_owner` runs migrations, `oryn_desk_runtime` runs serve/worker (wired in `deploy/compose.yml` via `DATABASE_URL` for runtime and the migrate service's owner URL); the Compose inline `init_roles` config runs the same bootstrap as `deploy/init-roles.sh`. Runtime services do not receive owner credentials. Migration `0002` makes property host tone inherit tenant settings and adds `UNIQUE (tenant_id, property_id, source)` on `property_knowledge`.
- Backups: Coolify volume backup schedule enabled daily at 02:00 UTC on `postgres-data` with 7-day/7-copy local retention; restore drill runbook lives in `docs/DEPLOY.md`. Before production, schedule an off-host `pg_dump -Fc` upload and execute the restore drill. S3 destination attach and drill execution remain P1 human actions.
- `GET /healthz` on the app port; Docker `HEALTHCHECK` runs `oryn-desk healthcheck` (distroless has no shell). Metrics are served only on `METRICS_ADDR` (default `127.0.0.1:9090`), never publicly; `/metrics` on the public app port returns 404. Metric series are registered but not yet incremented.

## Local development

```
make up       # Postgres PG19 + pgvector on localhost:15439
make migrate
make seed
make test     # go vet + go test -race -shuffle=on -count=1 ./...
make run      # serve on :8080
make worker
```

Icons/Tabler/HTMX assets are vendored under `internal/web/static/` with licenses in `THIRD_PARTY_LICENSES.txt`.
