# MVP verification evidence

Date: 2026-12-15. Compiled from raw command output and GitHub/Coolify state
captured during the takeover and staging deploy.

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
- Image: `ghcr.io/wari-sul/oryn-desk:sha-41ad03c`, digest
  `sha256:1ab2fdd966ec4873f3349d227d4ec77456afac00dca3236e01cd3180161f9a4e`.
- Live Compose source matches `deploy/compose.yml` at commit `41ad03c`.
- Secrets are not in the repo; staging values live in the Coolify service
  environment and a root-only local copy at
  `/root/.config/oryn-desk/staging.env` (mode 600). Demo owner email:
  `owner@demo.oryn.local`. Do not copy the password into docs or logs.

## Commits and CI

- `2f34402` integration: wire real services into serve and worker (#11).
  PR CI run 49645082405: static pass, test pass, e2e-smoke pass, image
  skipped (PR).
- `41ad03c` deploy: make Coolify compose self-contained and least-privilege
  (#12). PR CI run 49645981111: static pass, test pass, e2e-smoke pass.
- `41ad03c` main CI run 49646352437: success, including `image` job pushing
  `sha-41ad03c` and `latest` to GHCR.
- Earlier merged lane PRs: #1 L0 foundation, #3 L0 demo seed, #7 L1 auth,
  #9 L2 PMS adapter, #4 L3 sync/knowledge, #8 L5 AI runtime, #5 L6 host
  workflow, #10 seed/test alignment, #6 L4 messaging/queue, #2 L7 dashboard.

## Local verification (raw commands)

Docker `golang:1.27.5-bookworm` against PG19/pgvector on port 15439:

```
gofmt -l .                 # no output
go vet ./...               # clean
go test -race -shuffle=on -count=1 ./...
ok github.com/wari-sul/oryn-desk/internal/ai         5.215s
ok github.com/wari-sul/oryn-desk/internal/config     1.020s
ok github.com/wari-sul/oryn-desk/internal/events     1.069s
ok github.com/wari-sul/oryn-desk/internal/knowledge  2.982s
ok github.com/wari-sul/oryn-desk/internal/pms        1.032s
ok github.com/wari-sul/oryn-desk/internal/queue     16.705s
ok github.com/wari-sul/oryn-desk/internal/store     19.122s
ok github.com/wari-sul/oryn-desk/internal/sync       6.709s
ok github.com/wari-sul/oryn-desk/internal/web       11.398s
ok github.com/wari-sul/oryn-desk/internal/workflow  14.864s
```

Local binary `migrate` + `seed` + `serve` + `worker` + `scripts/e2e-smoke.sh`
passed every step (healthz, internal metrics, login/CSRF, signed mock
webhook, inbox draft, approve/send, escalation, sandbox eval 10/10, logout).

Compose verification: `docker compose -f deploy/compose.yml config` passed;
fresh `oryn-compose-test` PG19/pgvector stack ran the inline init config,
created all four roles with correct NOSUPERUSER/BYPASSRLS flags, and both
`oryn_desk_runtime` and `oryn_desk_owner` password logins succeeded; stack
and volume were removed.

## Staging smoke (2026-12-15T21:09Z)

`scripts/e2e-smoke.sh` against `https://oryn-desk.orpheusai.app` with
`SKIP_METRICS=1` (the metrics port is internal-only):

```
PASS: /healthz
PASS: /metrics skipped (SKIP_METRICS set)
PASS: login and CSRF extraction
PASS: signed mock webhook accepted
PASS: conversation appeared in inbox
PASS: draft found for review
PASS: draft approve POST returned 303
PASS: draft reached approved/sent state
PASS: signed mock webhook accepted (escalation)
PASS: escalation surfaced (action item or inbox)
PASS: sandbox eval suite passed
PASS: after logout /inbox returned 303
PASS: after logout / returned 303
PASS: ORYN Desk smoke complete (run 1797369381-790408)
```

Additional staging checks: valid-payload request with a bad webhook signature
returned HTTP 401; `GET /metrics` on the public domain returned HTTP 404;
`/healthz` returned `ok` with valid TLS; authenticated `/inbox`, `/properties`,
and `/sandbox` rendered seeded data (Sunny Loft, Marina Penthouse, Clara
Morales, Mateo Silva).

## Backups

Coolify volume backup schedule created on `postgres-data`:
`frequency=0 2 * * *`, enabled, local retention 7 days / 7 copies,
`save_s3=false`, timeout 600s. A manual `backup_run` was queued against the
schedule. S3 destination attach is still a human action (see
`docs/DEPLOY.md`).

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
- Live DeepSeek API smoke not run; `LLM_API_KEY` is empty on staging and the
  deterministic fake provider is used (`ai_turns.model = fake`).
- S3 backup destination is not attached; staging backups are local only.
  Restore drill runbook exists in `docs/DEPLOY.md` but was not executed.
- Metrics remain internal-only; remote smoke uses `SKIP_METRICS=1` while CI
  asserts `/metrics`.
