# MVP verification evidence

Date: 2026-12-16. Compiled from raw command output and GitHub/Coolify state
captured during implementation, staging deploy, and DeepSeek live validation.

## Deployed staging

- URL: https://oryn-desk.orpheusai.app (TLS verified with Let's Encrypt cert
  issued for `oryn-desk.orpheusai.app`).
- Coolify: instance `coolify-orp`, project ORYN (`mfbfgv6bob2tr1xb28sltmxu`),
  environment production (`bek9cquoxnfnnofk8ismtpvd`), server `orp-rp-01`,
  service `oryn-desk` (`ckbpvhp8pqm6d2l98msmvzdk`).
- Service components: serve `ocejjkrplkgrhojdzoglocnr`, worker
  `disu9mnycp2wrbq4nopcydp1`, migrate `mzf35ny4nfs3gyburpwlrpti`, postgres
  `uhx5ugqefcibhrepjfukfnss`. Service and runtime components were
  `running:healthy`; migrate exited 0 after applying migrations.
- Image: `ghcr.io/wari-sul/oryn-desk:sha-f80cbde`, digest
  `sha256:8df96f0f7473178844107918e14c2b4da351c7d0aecc7894ef319533114e8af6`.
- Live Compose source matches `deploy/compose.yml` at commit `f80cbde`.
- Provider settings on staging: `LLM_BASE_URL=https://api.deepseek.com`,
  `LLM_MODEL=deepseek-flash`, `LLM_THINKING=enabled`,
  `LLM_REASONING_EFFORT=high`, real key stored in Coolify env only.
- Secrets are not in the repo; staging values live in the Coolify service
  environment and a root-only local copy at
  `/root/.config/oryn-desk/staging.env` (mode 600). Demo owner email:
  `owner@demo.oryn.local`. Do not copy the password into docs or logs.

## Commits and CI

- `510feac` ai: add DeepSeek thinking controls and reasoning round-trip (#14).
  PR CI run 49687060531 success; main CI run 49687294634 success incl image.
- `0469e9f` fix: avoid false guardrail blocks on credential negation words
  (#15). PR CI run 49688291135 success; main CI run 49688512428 success incl
  image.
- `f80cbde` fix: require credential-shaped tokens in guardrail disclosures
  (#16). PR CI run 49689468176 success; main CI run 49689689308 success incl
  image.
- Earlier merged lane PRs: #1 L0 foundation, #3 L0 demo seed, #7 L1 auth,
  #9 L2 PMS adapter, #4 L3 sync/knowledge, #8 L5 AI runtime, #5 L6 host
  workflow, #10 seed/test alignment, #6 L4 messaging/queue, #2 L7 dashboard,
  #11 integration wiring, #12 Coolify compose hardening, #13 evidence/docs.

## DeepSeek live verification

- Local env-gated live tests using the staging key from a root-only env file
  (key never printed):
  - `TestLiveDeepSeekSmoke`: PASS 0.53s.
  - `TestLiveDeepSeekThinkingToolRoundTrip`: PASS 2.79s, including a real
    tool call and `reasoning_content` passed back on the follow-up request.
- Staging live sandbox turn with real DeepSeek: model `deepseek-flash`,
  latency ~3.1s, prompt 2208 tokens / completion 832 tokens, Guardrail
  `Allowed`, draft grounded in property knowledge and transparently flagged
  missing check-in/parking details instead of inventing them.
- Staging full smoke with real DeepSeek, run `1797383445-1276852`, all 14
  checks passed: signed mock webhook -> inbox draft -> approve/send ->
  escalation webhook -> sandbox eval with no failing cases -> logout redirect.

## DeepSeek thinking mode

- DeepSeek docs define thinking control as OpenAI-format request fields
  `thinking: {"type": "enabled"|"disabled"}` and `reasoning_effort` `low`,
  `high`, or `max`, with thinking enabled by default at `high`.
- `LLM_THINKING` and `LLM_REASONING_EFFORT` are wired through config and
  `OpenAIProviderWithOptions`; staging sets both explicitly.
- With tools and thinking enabled, DeepSeek requires `reasoning_content` to
  be passed back on assistant messages in later rounds; the provider and
  engine now preserve and return it. It is not written to `ai_turns`.

## Local verification (raw commands)

Docker `golang:1.27.5-bookworm` against PG19/pgvector on port 15439:

```
gofmt -l .                 # no output
go vet ./...               # clean
go test -race -shuffle=on -count=1 ./...
ok github.com/wari-sul/oryn-desk/internal/ai         4.833s
ok github.com/wari-sul/oryn-desk/internal/config     1.014s
ok github.com/wari-sul/oryn-desk/internal/events     1.016s
ok github.com/wari-sul/oryn-desk/internal/knowledge  3.976s
ok github.com/wari-sul/oryn-desk/internal/pms        1.033s
ok github.com/wari-sul/oryn-desk/internal/queue     13.751s
ok github.com/wari-sul/oryn-desk/internal/store     15.669s
ok github.com/wari-sul/oryn-desk/internal/sync       5.594s
ok github.com/wari-sul/oryn-desk/internal/web        9.824s
ok github.com/wari-sul/oryn-desk/internal/workflow  13.916s
```

Local binary `migrate` + `seed` + `serve` + `worker` + `scripts/e2e-smoke.sh`
passed every step (healthz, internal metrics, login/CSRF, signed mock
webhook, inbox draft, approve/send, escalation, sandbox eval 10/10, logout).

Compose verification: `docker compose -f deploy/compose.yml config` passed;
fresh `oryn-compose-test` PG19/pgvector stack ran the inline init config,
created all four roles with correct NOSUPERUSER/BYPASSRLS flags, and both
`oryn_desk_runtime` and `oryn_desk_owner` password logins succeeded; stack
and volume were removed.

## Staging health and boundaries

- `GET /healthz` returns `ok` with valid TLS; `/login` 200; public `/metrics`
  returns 404; valid-payload bad webhook signature returns 401.
- Authenticated `/inbox`, `/properties`, and `/sandbox` render seeded data
  (Sunny Loft, Marina Penthouse, Clara Morales, Mateo Silva).
- Coolify volume backup schedule enabled on `postgres-data` at `0 2 * * *`,
  7-day / 7-copy local retention; initial backup queued. S3 destination
  attach remains a human action (see `docs/DEPLOY.md`).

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

## Deferred / known gaps

- Hostaway adapter is P1 and not implemented; mock adapter is complete.
- S3 backup destination is not attached; staging backups are local only.
  Restore drill runbook exists in `docs/DEPLOY.md` but was not executed.
- Metrics remain internal-only; remote smoke uses `SKIP_METRICS=1` while CI
  asserts `/metrics`.
