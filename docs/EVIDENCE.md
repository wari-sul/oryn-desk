# PRC verification evidence

Date: 2026-12-16. Compiled from raw command output, CI runs, Coolify state,
independent audits, and live staging smoke with real DeepSeek.

## Release classification

**Mock-PMS pilot release candidate.** Staging is deployed, healthy, and
passing the tightened end-to-end smoke with real DeepSeek and thinking mode.
The PRC wave fixed the security, readiness, UI, and final-review findings
listed below. Production general availability still needs the remaining
gates in "Known production gaps", especially Hostaway (P1), first-tenant
onboarding (seed is refused in production), and off-host backups with an
executed restore drill.

## Deployed staging

- URL: https://oryn-desk.orpheusai.app (valid Let's Encrypt TLS for
  `oryn-desk.orpheusai.app`).
- Coolify: instance `coolify-orp`, project ORYN (`mfbfgv6bob2tr1xb28sltmxu`),
  environment production (`bek9cquoxnfnnofk8ismtpvd`), server `orp-rp-01`,
  service `oryn-desk` (`ckbpvhp8pqm6d2l98msmvzdk`).
- Components: serve `ocejjkrplkgrhojdzoglocnr`, worker
  `disu9mnycp2wrbq4nopcydp1`, migrate `mzf35ny4nfs3gyburpwlrpti`, postgres
  `uhx5ugqefcibhrepjfukfnss`. Service, serve, worker, and postgres were
  `running:healthy`; migrate exited after migrations.
- Image: `ghcr.io/wari-sul/oryn-desk:sha-1352bb8`, digest
  `sha256:d2c665c78fbb6aae83f18c6dafd1d980a4c307fb0c716cb7a0e94e501a4bcb95`.
  Coolify's live Compose source matches `deploy/compose.yml` on main. The
  deployed runtime commit is `1352bb8`; later docs-only commits do not change
  runtime code.
- Migration 0002 (host tone inheritance and `property_knowledge` uniqueness)
  applied successfully during the PRC deploy (`migrations applied count=1`);
  the final redeploy reported `count=0`.
- Staging provider settings: `LLM_BASE_URL=https://api.deepseek.com`,
  `LLM_MODEL=deepseek-flash`, `LLM_THINKING=enabled`,
  `LLM_REASONING_EFFORT=high`; real API key stored only in Coolify env and a
  root-only local copy at `/root/.config/oryn-desk/staging.env` (mode 600).
- Demo owner email: `owner@demo.oryn.local`. Never copy passwords into docs
  or logs.

## Commits, PRs, and CI

Deployed runtime commit: `1352bb8`. Main CI run [49706660570](https://github.com/wari-sul/oryn-desk/actions/runs/49706660570):
`static`, `test`, `e2e-smoke`, and `image` all success, pushing
`sha-1352bb8` and `latest`. Earlier main run 49705295171 on `d9cd357` was
also green and included the same backend hardening.

PRC wave merged PRs (all PR checks and resulting main runs green):

- #18 Tabler UI polish and persistent dark mode (`f91cff2`)
- #19 web UX fixes, login hardening, sandbox and security headers (`92bc76d`)
- #20 workflow, queue, and PMS correctness (`ddf87e7`)
- #21 ops fail-closed production config, seed refusal, required pinned image
  (`2be676d`)
- #22 guardrail and hard-escalation audit gaps (`699d412`)
- #23 tenant host tone inheritance, knowledge uniqueness, sync/webhook
  routing (`670b522`)
- #24 web UX follow-ups: save confirmations, inbox refresh, sandbox labels,
  access UI (`16f1ba6`)
- #25 trusted-proxy login limits, htmx 4 error handling, panic/500 logging,
  simulator gate, restart policies (`9c001b7`)
- #26 pre-LLM escalation persistence, failed-send visibility and retry,
  safer autopilot routing, tightened smoke (`d9cd357`)
- #27 message delivery status badges in inbox and refreshed PRC evidence
  (`1352bb8`)

Earlier merges: #1-#13 foundation through MVP/deploy/evidence, #14 DeepSeek
thinking controls and reasoning round-trip, #15-#16 guardrail false-positive
fixes, #17 live DeepSeek evidence.

## PRC hardening delivered

- Security: login Argon2 concurrency semaphore, per-email/per-IP failure
  limiter with trusted private-proxy last-hop X-Forwarded-For handling, body
  caps, server timeouts, `Cache-Control: no-store`, security headers with
  conservative CSP, owner/manager gates on knowledge and sandbox, agent
  credential redaction and no Wi-Fi password echo, property access validation
  and audit log, draft-conversation ownership check, safe panic/500 slog
  logging, simulator disabled when mock PMS is off.
- AI safety: hard escalation persists before any provider call so model
  outages cannot swallow safety reports; escalation/reply false positives
  removed; guardrail inflections, credential filler/lowercase/keypad cases
  and `per night` rate bypasses covered; claim-aware number grounding so
  times/dates/identifiers do not ground unrelated money/quantities; autopilot
  blocked for escalated threads and null-property routing; empty provider
  choices error; DeepSeek thinking `reasoning_content` round-trip.
- Workflow and data: conflict-safe concurrent webhook conversation creation,
  explicit property/guest/reservation routing fields, sync conversation
  linking and draft enqueue for routed inbound messages, retry-safe tool side
  effects and tenant predicates, trigger-history dedupe, UUID restart-safe
  mock IDs, permanent/exhausted send failures mark `failed` and create a
  deduped urgent action item, re-approve revives failed sends, `:443`
  network errors stay transient, queue pool floor and closure accounting,
  worker shutdown awaits sync poll.
- Schema/ops: migration 0002 host tone inheritance and knowledge uniqueness
  with dedupe, atomic knowledge upsert, production fail-closed config
  (LLM key, secure cookie, mock PMS off), production seed refusal, required
  pinned `ORYN_DESK_IMAGE`, restart policies, real-DeepSeek thinking env
  controls.
- UI/UX: Tabler-native layout/components, responsive collapsible sidebar,
  persistent dark mode toggle with system preference and no-flash bootstrap,
  draft action forms gated by status, settings sync DOM/alerts fixed,
  HTMX 4 event names and no-swap error handling with visible alerts, loading
  affordance, save confirmations, inbox main refresh and queued-draft poll,
  richer sandbox reservation labels and empty-message validation, role-gated
  property access UI, message delivery status badges.

## Verification evidence

- Main CI `49706660570` on `1352bb8`: static, race test suite, e2e smoke,
  and image build/push all success. Main CI `49705295171` on `d9cd357` also
  passed all four jobs.
- Independent audits during PRC: security audit (7 blockers / 7 majors
  triaged into fixes), readiness audit, and final Claude Opus advisor review
  (six quick gaps fixed in #25/#26). Advisor classification after fixes:
  mock-PMS pilot RC once deployed and smoked; production gates listed below.
- Final staging smoke with real DeepSeek, tightened script run
  `1797390354-1838163`, all 14 checks passed: `/healthz`, login/CSRF, signed
  mock webhook with `property_external_id`, inbox draft, approve POST,
  `this run's draft message reached sent state`, escalation webhook,
  `escalation surfaced on this run's conversation`, sandbox eval no failing
  cases, and logout redirects. `SKIP_METRICS=1` was used because metrics is
  internal-only; public `/metrics` returned 404. Previous PRC smoke runs
  `1797389820-1813535` and `1797387876-1663628` also passed.
- Staging UI check: login HTML contains `data-bs-theme`, theme toggle,
  `tabler.min.css`, htmx, and CSRF markers. Agent-role login on staging saw
  no access credential form and no seeded door/Wi-Fi secrets in property
  HTML; access-custody UI is owner/manager only.
- Real DeepSeek live tests (env-gated, key never printed):
  `TestLiveDeepSeekSmoke` PASS 0.53s; `TestLiveDeepSeekThinkingToolRoundTrip`
  PASS 2.79s (real tool call plus `reasoning_content` round-trip). Staging
  sandbox turn returned model `deepseek-flash`, ~3.1s latency, Guardrail
  `Allowed`, grounded answer.
- Local lane tests (Docker `golang:1.27.5-bookworm` against PG19/pgvector):
  focused packages all passed after each lane, including full `./...` race
  runs reported by lane PRs; `gofmt`/`go vet` clean. Compose config validated
  with test env values; inline init roles verified with runtime/owner logins.
- Coolify volume backup schedule enabled on `postgres-data` at `0 2 * * *`,
  7-day/7-copy local retention; initial backup queued.

## Eval status

`Engine.RunEval(nil)` / `POST /sandbox/eval` run `ai.DefaultEvalCases()`
(10 generic grounded/language/escalation cases) and pass 10/10 with the fake
provider in unit tests and with no failing cases on staging real DeepSeek.
Fixture scenario E08-E12/E15 escalation rules, inflections, French, numeric
grounding collisions, credential bypasses, and reply false-positive cases
are covered in `internal/ai/guardrail_test.go`; access-window/tenant/autopilot
cases are covered in `internal/knowledge`, `internal/workflow`,
`internal/sync`, and `internal/web` tests. Live smoke is env-gated via
`LLM_LIVE_SMOKE=1` and did not run in CI.

## Versions pinned

- Go 1.27.5; pgx v5.13.0; goose v3.30.2; golang.org/x/crypto v0.62.0;
  google/uuid v1.6.0.
- PostgreSQL 19 with pgvector 1.0.0 image pinned by digest:
  `pgvector/pgvector:1.0.0-pg19@sha256:982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837`.
- Builder `golang:1.27.5-bookworm` and distroless nonroot runtime pinned by
  digest in `deploy/Dockerfile`.
- Tabler core 1.8.4, Tabler icons 3.59.0, htmx 4.0.2 vendored with licenses
  in `internal/web/static/THIRD_PARTY_LICENSES.txt`.
- Actions: checkout@v7, setup-go@v7, cache@v6, docker/login-action@v4,
  docker/metadata-action@v6, docker/build-push-action@v7.

## Known production gaps (accepted for pilot RC)

- Hostaway adapter is P1 and not implemented; only Mock PMS is registered.
- `APP_ENV=production` refuses seed, and there is no first-tenant bootstrap
  command yet. Add a one-shot bootstrap path before a real production launch.
- Backups are a daily local Coolify volume schedule with no S3 destination
  attached and no executed restore drill. Schedule off-host `pg_dump -Fc`,
  attach S3, and complete the `docs/DEPLOY.md` runbook before production.
- `/metrics` series are registered but not yet incremented; use logs
  (`job dead-lettered`, panic/500 logs) and urgent action items for now.
- CI e2e runs migrate/seed through the bootstrap superuser and `SET ROLE`
  while staging smoke exercises the real runtime-role deployment path.
- Expired sessions are not purged on a schedule; worker runs one job per kind
  at a time; sync poll is full reconcile per worker.
- Guardrail and escalation rules remain heuristic for edge phrasings; live
  model eval and review remain recommended before broad exposure.
