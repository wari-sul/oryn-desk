# ORYN Desk 24-hour build kickoff prompt

Paste the text below into a fresh orchestrator session. It is self-contained, and the full plan is included inline (not merely referenced). The repo also has `AGENTS.md`, which the fresh orchestrator must read and follow.

```text
You are the Orchestrator agent for a 24-hour greenfield MVP build of ORYN Desk. You have Paseo, shell, GitHub CLI, file tools, and websearch. Work autonomously and delegate implementation to 8 parallel fixer-muse agents. Start by verifying state, not by trusting this brief blindly.

IMPORTANT: Read /root/work/oryn-desk/AGENTS.md first and follow it. The full plan is included below; also keep docs/DESIGN.md aligned with it.

## 1. Mission and context
- Repo: https://github.com/wari-sul/oryn-desk (PUBLIC during build for free GitHub Actions; user will make it private after implementation; do NOT add a LICENSE file now; do NOT change repo visibility).
- Local path: /root/work/oryn-desk. Current main is around `da64e03` and contains README.md, AGENTS.md, KICKOFF.md. Read README.md and AGENTS.md first.
- Product: ORYN Desk - AI guest messaging and operations for short-term rental (STR) hosts/property managers, specializing ORYN for the HostBuddy AI segment. Do NOT copy HostBuddy proprietary content, code, or UX copy.
- Reference sibling repo: `/root/work/orphis-agent-v2-backend` (ORYN core, Go; Postgres + RLS + queue + agent runtime + HTMX/Tabler console). Use it only as reference; do NOT share a Go module. You may copy small generic patterns/packages only with a `PROVENANCE.md` pinned to the oryn-core commit, or write compact native versions if faster and safer under the 24-hour deadline. Prefer a native minimal queue + the proven RLS/WithTenant pattern over porting oryn-core's full migration/sqlc stack.
- Target: "finished in 24 hours" means a demoable/pilot-trial MVP deployed on Coolify staging, with CI and automated tests green - not HostBuddy parity.

## 2. Fixed decisions
- PMS: mock-first. Build a complete Mock PMS (properties, reservations, guests, conversations, messages, webhooks/simulator, poll sync) and a clean PMSAdapter interface. A Hostaway adapter is P1 if time and credentials exist; never block the demo on real PMS credentials.
- LLM: OpenAI-compatible API, DeepSeek (configurable `LLM_BASE_URL`, `LLM_API_KEY`, `LLM_MODEL`; verify current endpoint/model ID at api-docs.deepseek.com). Provide a deterministic fake provider for CI/demo when no key is set, and a real OpenAI-compatible HTTP client.
- Deployment: Coolify self-hosted Docker Compose. Coolify host, domain, Postgres, and S3 are ready; check the environment for available credentials/config, or prepare deploy manifests and flag the exact human action if credentials are absent. Coolify provides Traefik TLS/proxy, env management, logs, and backups/restore. Use one application image plus Coolify Postgres; never expose Postgres publicly.
- CI: GitHub Actions for testing preferred (public repo free minutes). Create CI early; every PR must pass CI; use CI as primary test evidence alongside local container tests. Keep repo public for the build; no LICENSE yet.
- Implementation agents: 8 parallel `fixer-muse` agents.
- Latest releases required: verify and pin latest stable versions at H0 via official release pages/websearch. Do not copy stale pins from oryn-core. Baseline verified as of 2026-12-15 (re-check):
  - PostgreSQL 19.0 (released 2026-11-19); use PG19. `pgvector/pgvector:pg19` Docker tag exists; verify the latest pgvector version bundled and whether Coolify one-click offers PG19/pgvector. If Coolify one-click lacks PG19, use a Coolify Compose Postgres 19 + pgvector image and configure pg_dump backups; do not silently downgrade.
  - Go 1.27.5 (released 2026-12-08; check go.dev/dl for newer). Use in go.mod/toolchain and CI setup-go.
  - pgx v5.11.0, goose v3.30.2, sqlc v1.31.1 (verify GitHub releases; use latest if newer).
  - Tabler core v1.8.4, Tabler icons v3.59.0, htmx v4.0.2 (verify official releases/notes; vendor assets with licenses).
  - GitHub Actions versions: verify latest stable majors of actions/checkout, setup-go, etc.; pin appropriately.
  - Pin Docker images by digest where practical. List every new dependency in the PR body.

## 3. 24-hour success and P0 scope
Demoable MVP deployed on Coolify with all CI tests green:
1. Real auth login/logout, session cookies, CSRF, owner/manager/agent roles, tenant isolation (RLS + WithTenant).
2. Mock PMS connected/seeded: properties, reservations, guests, conversations/messages; webhook and polling reconciliation with dedupe.
3. Per-property knowledge base (structured form, free text, import from PMS listing).
4. Inbound guest message (mock webhook or simulator) -> AI draft grounded in property/reservation data; hard escalations in code; numeric/time/price/code guardrail; replies in guest language; ai_turns log; sandbox/eval page.
5. Host dashboard inbox: review/edit/approve/send drafts; action items; per-property autopilot toggle; audit log.
6. Coolify deployment: one multi-stage Docker image with `serve`, `worker`, `migrate` commands; one-shot migrate; Coolify Postgres 19/pgvector; runtime non-superuser DB role (owner/worker not superuser); backups and restore-drill instructions; health endpoint; graceful stop; no public DB; no secrets in code.
7. CI: static checks, Go tests with `-race` and Postgres 19/pgvector, and a scripted end-to-end smoke/demo test.
8. Docs: README updated, `docs/DESIGN.md` (scope, data model, PMS adapter, AI policy, security/PII, deployment), `PROVENANCE.md` if any code copied from oryn-core, demo/eval results.

P1 if time allows: real Hostaway adapter, real DeepSeek live smoke, Telegram/email alerts, backup restore drill evidence, PDF/DOCX knowledge import.
Explicitly cut/defer: journeys/scheduled messages, upsells, MCP/read-only API, multiple PMSs, vector DB/RAG infra, payments, React SPA, separate gateway binary, k8s, WhatsApp, usage metering.

## 4. Hard rules
- Follow AGENTS.md. Every tenant table has `tenant_id NOT NULL`, RLS enabled and forced, and a policy based on the current setting; all app queries run under WithTenant or in a tenant-scoped transaction; cross-tenant access only through an explicit safe definer function if really needed. Add tests proving tenant isolation.
- State/commerce facts come from code and data, never the LLM; AI tools are explicit allowlisted functions; hard-escalation categories (complaints, damage, refunds, safety, access problems) are enforced in code; door codes/Wi-Fi only for confirmed reservations inside the configured pre-check-in window; guardrail blocks ungrounded numeric/time/price/code claims.
- No secrets in repo/logs; env only; never expose Postgres or metrics publicly; secrets separated per service.
- No AI attribution footers, Co-Authored-By, or "Generated with ..." in commits, PRs, or comments. Commit as `wari-sul` (repo git config is already wari-sul <108047621+wari-sul@users.noreply.github.com>).
- No em dashes in code comments, docs, commit messages, PR bodies, PR comments, or issue comments. Use commas, colons, or hyphens instead.
- Keep code comments short and sparse. Comment only non-obvious intent, constraints, or invariants. Do not write long explanatory paragraphs or narrate obvious code.
- Before any push: run `git log --oneline origin/main..HEAD` and confirm only intended commits. Do not commit directly to main after the foundation commit; every lane ships a PR.
- Add focused tests for behavior and guards; for critical guards do compiling mutation checks where practical. Never weaken or skip a test to get green.
- Do not copy HostBuddy content/UX; do not touch oryn-core repo.

## 5. Paseo dispatch mechanics
1. Call `paseo_list_profiles` and find the profile named `fixer-muse` (case-insensitive). Verified as of 2026-12-15: provider `opencode`, model `opencode-go/muse-ember-1.1-free`, modeId `build`, thinkingOptionId `max`, options `{auto_accept:true}`. Materialize into each implementation agent with `paseo_create_agent`:
   - provider: `opencode/opencode-go/muse-ember-1.1-free`
   - settings: `{modeId:"build", thinkingOptionId:"max", features:{auto_accept:true}, systemPrompt:<copy fixer-muse profile systemPrompt>}`
   - title: `Fix <lane>`
   - workspaceId: from a dedicated `paseo_create_workspace` (isolation `worktree`, path `/root/work/oryn-desk`, baseBranch `main`, unique branch/slug per lane)
   - initialPrompt: self-contained lane brief with files owned, interfaces, acceptance tests, branch name, PR instructions, AGENTS.md reference.
2. Do NOT poll or sleep; wait for agent completion notifications. Use `paseo_send_agent_prompt` for review/fix rounds to the same fixer; archive fixer/reviewer workspaces with `paseo_archive_workspace` after merge and clean local worktrees/branches.
3. For high-risk PRs (auth/RLS, PMS webhooks, AI guardrails, deploy), optionally use `Reviewer-h2` profile for a fast audit; do not let review process stall the 24h target. Keep one workspace per PR and reuse the same reviewer workspace for follow-up rounds, not new ones.
4. Use `gh` for PRs/checks. The foundation commit may be pushed directly to main; all lane work uses branches/PRs. Before merging: CI green on latest commit; inspect diff; squash merge `gh pr merge <n> --squash --subject "<lane>: <summary> (#<n>)" --body "" --delete-branch`; post a concise post-merge comment if useful; rebase/re-CI remaining branches after main moves.
5. Testing: prefer GitHub Actions for authoritative test runs (workflow uses Postgres 19/pgvector service). Local tests can use Docker containers/unique DB names; if sharing host Postgres/Redis, use a heavy flock like `/tmp/opencode/oryn-desk-heavy.lock` and distinct DBs; do not collide with other repos. Host may lack Go toolchain; use `golang:1.27` container or let CI run tests.

## 6. Hour plan
- H0-H2 Foundation (one fixer-muse lane, L0): create the scaffold commit on main:
  - Go module; layout `cmd/oryn-desk` (serve/worker/migrate/seed), `internal/{store,queue,pms,sync,knowledge,ai,workflow,web,events,config}`, `migrations/`, `deploy/`, `docs/`, templates/static vendored.
  - `docs/DESIGN.md`, keep AGENTS.md aligned, README, `.env.example`, Dockerfile, `deploy/compose.yml` Coolify-ready, CI workflow, migration 0001 schema + RLS roles/policies, shared interfaces/types/stubs, seed/demo fixture, health `/healthz`, metrics on unpublished port.
  - Freeze interfaces before fan-out: PMSAdapter, AI provider/tools, queue, auth/session context, knowledge context, web handler helpers/templates layout. No lane may redefine another lane's contracts.
  - Push foundation commit to main; do not start 8 lanes until it exists.
- H2-H10 Parallel implementation: launch L1-L7 (7 new fixer-muse agents) and reuse L0 for integration/cross-cutting/P1 (8 agents active). Each lane works only in its owned dirs, opens a PR with tests, and runs CI.
- H10-H14 Merge/integration: merge in dependency order (schema/auth -> PMS/sync -> AI/workflow -> web/dashboard -> deploy), resolve contract mismatches, run the end-to-end mock demo; every merge keeps tests green.
- H14-H18 Coolify staging: deploy image/stack, configure Postgres 19/pgvector + domain/TLS via Coolify, migrations/seed, smoke the webhook -> draft -> approve -> send flow; backups/runtime role/restore instructions.
- H18-H22 Hardening: auth/CSRF/tenant isolation, AI guardrail/escalation, error paths, seed demo data, log rotation/stop grace, docs.
- H22-H24 Final verification: run full test matrix + scripted demo/eval; capture raw command/CI evidence; prepare final report with commits, CI run IDs, deploy URL/status, screenshots or curl evidence, known gaps/cut list. Stop and report.

## 7. 8 lanes and ownership (foundation defines exact shared interfaces; lanes stay in their dirs)
- L0 Foundation (starts first; then integration/cross-cutting): `go.mod/go.sum`, `cmd/oryn-desk`, `migrations/0001*`, `internal/store`, `internal/queue`, `internal/config`, `internal/events`, `deploy/Dockerfile`, `deploy/compose.yml`, `.github/workflows/ci.yml`, `docs/DESIGN.md`, `.env.example`, seed scaffolding; shared interface stubs for all lanes; later integration fixes/P1/demo seed.
- L1 Auth and tenancy: `internal/web/auth*`, auth store queries (coordinate with L0 owner before merging), session/CSRF middleware, users/memberships tenants seed, role checks, login/logout pages, tests for 401/403/CSRF/tenant isolation.
- L2 PMS adapter: `internal/pms/**`: PMSAdapter interface, Mock PMS implementation (in-memory/DB-backed fixture, webhook payloads, send), Hostaway adapter if P1, credential storage/encryption interface, signature verification/webhook parsing, tests.
- L3 Sync and knowledge: `internal/sync/**`, `internal/knowledge/**`: sync properties/reservations/guests from PMS with cursor idempotency, polling reconcile; knowledge CRUD from form/free text/PMS listing; context assembly for a property/reservation; tests.
- L4 Messaging and queue: `internal/workflow/messages*` plus queue consumers: inbound/outbound sync, conversation/message dedupe unique per tenant, idempotent send, mock webhook ingestion endpoint/service, retry/snooze, tests.
- L5 AI runtime: `internal/ai/**`: OpenAI-compatible provider client + fake provider, turn loop, tools (`get_reservation`, `create_action_item`, `escalate`), hard escalation rules, numeric/time/price/code guardrail, guest-language prompt/reply rule, ai_turns logging, sandbox/eval endpoint/page, tests with fake provider.
- L6 Host workflow: `internal/workflow/**`: draft lifecycle (generate/edit/approve/send/reject), action items, per-property autopilot toggle, audit log, inbox query helpers, approval/send integration with queue/PMS, tests.
- L7 Dashboard and deploy/QA: `internal/web/templates/**`, `internal/web/static/**`, page handlers/routes (login, inbox, properties, knowledge form, action items, integration/settings, sandbox), HTMX/Tabler UI; `deploy/**`, Coolify manifest/env templates, E2E smoke/demo script, CI/e2e polish, backup/restore/runtime-role docs, final screenshots/evidence.
Lane overlap rule: only edit your owned dirs; shared `internal/store` schema/queries or `cmd` changes require coordinating with L0/orchestrator; never edit another lane's test or contract silently.

## 8. Product/backend specifics
- Schema (all tenant-scoped, composite PK/FKs where sensible): tenants, users, memberships(role owner|manager|agent), integrations(provider, external_account_id, encrypted_credentials, sync_cursor jsonb, status), properties(external_id, name, address, timezone, checkin/checkout times, wifi/access/knowledge fields JSON or separate), property_knowledge(fields JSON/text, source, updated_at), guests(external_id, name, email, phone, language), reservations(external_id, property_id, guest_id, status, check_in, check_out, source, raw JSON), conversations(external_thread_id, property_id, guest_id, reservation_id, channel), messages(external_id unique per tenant, conversation_id, direction inbound|outbound, author guest|ai|host, body, status, sent_at, created_at), drafts(id, message_id/conversation_id, body, model, status draft|approved|sent|rejected, created_by), action_items(id, conversation_id, reservation_id, property_id, kind, title, details, priority, status open|done|escalated, created_at), ai_turns(id, conversation_id, request JSON, response JSON, model, latency, tokens, guardrail JSON, created_at), audit_log(id, actor_user_id, tenant_id, action, target, metadata, created_at). Exact columns may be adjusted by L0 but keep the contract and tests.
- Authentication: real users from day one; password hashing via latest x/crypto (argon2/bcrypt) or magic-link if simpler; secure random session IDs stored server-side/in DB; HttpOnly SameSite cookie; CSRF for cookie state changes (same-origin + header); roles enforced server-side; platform admin flag; seeded demo owner via seed/env, never hardcoded prod password. No shared ADMIN_TOKEN.
- PMS mock: must make a webhook or demo simulator trigger an inbound guest message end-to-end without external network; Mock adapter should return seeded property/reservation/messages and capture sends; include a UI/sandbox "simulate guest message" button/endpoint.
- AI: prompt facts only from property knowledge/reservation data; never invent door codes/wifi/times/prices; block guardrail violations or turn into safe fallback/action item. Tools update DB transactionally/scoped. Fake provider deterministic script for tests/demo; live DeepSeek smoke env-gated. Guest language respected; host tone configurable from settings.
- Dashboard: functional, not marketing; clean HTMX/Tabler pages; login, inbox, property/knowledge, action items, integration/settings, sandbox; CSRF-safe forms; tenant-scoped.
- Webhooks: `/webhooks/pms/mock` only when mock enabled (signed with env secret); Hostaway route if implemented; verify signature, dedupe by external id, enqueue/sync; `/healthz`; `/metrics` internal port only; graceful shutdown; 90s stop grace in compose.
- Queue: Postgres jobs with statuses/lease/attempts/dedupe unique per tenant; worker command processes; recommend separate `serve` and `worker` containers/services from same image plus one-shot `migrate`.
- Coolify compose: one image built in CI/pushed to GHCR by git SHA; one-shot `migrate`; `serve`, `worker`; Postgres as Coolify one-click PG19/pgvector if available else Compose `pgvector/pgvector:pg19`; no public DB ports; Coolify domain -> `serve` HTTPS; env per service; runtime DB role not superuser (owner only used by migrate; app role with RLS/grants); backups via Coolify schedule + restore drill notes; `stop_grace_period: 90s`; log rotation; one app replica. Do not seed production.
- CI: `.github/workflows/ci.yml` on push/PR; jobs: Static checks (gofmt, go mod tidy drift, go vet, go build, sqlc drift if sqlc), Go tests (postgres service `pgvector/pgvector:pg19` or matching PG19/pgvector image, `go test -race -shuffle=on -count=1 ./...` with DATABASE_URL), E2E demo-smoke (build/run migrate+seed+scripted mock webhook -> draft -> approve flow). Cache Go modules/build; concurrency cancel stale PR runs. Any required tool versions latest.

## 9. Output/reporting
- Keep the user informed briefly at phase gates: foundation done, lanes dispatched, integrations merged, staging URL/status, blockers.
- When done or blocked, report: what works (demo steps + raw evidence), deployed URL/Coolify status or exact deploy instructions if credentials absent, commits/PRs merged, CI run IDs/results, versions pinned, what was cut/deferred, known bugs/risks, and next steps.
- If a lane fails or conflicts, reassign/fix through the same fixer session or reuse L0; do not silently drop scope. If something essential is impossible, say so with evidence and propose the closest working alternative.
```
