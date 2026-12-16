# Deploying ORYN Desk on Coolify

This guide covers the Compose deployment in `deploy/compose.yml`: Postgres 19
with pgvector, a one-shot `migrate` service, and `serve` plus `worker` running
from one image. Postgres and metrics are never published to the host network.

## Architecture

| Service | Role | Public |
| --- | --- | --- |
| `postgres` | PG19 + pgvector database, internal network only | No |
| `migrate` | One-shot schema upgrade as `oryn_desk_owner` | No |
| `serve` | Dashboard, login, and webhooks on `:8080` | Yes, via Traefik |
| `worker` | Queue consumers (sync, draft generation, sends) | No |

Both app services use `stop_grace_period: 90s` and json-file log rotation
(10m x 3). The `serve` service exposes container port 8080; assign its
Coolify domain (`https://oryn-desk.orpheusai.app` on staging) on the `serve`
component so Coolify provisions the Traefik router and TLS certificate.

## Postgres 19 + pgvector

Check the Coolify one-click database list first. If it offers PostgreSQL 19
with the `vector` extension, you may use that database instead of the Compose
service, and point `DATABASE_URL` / `MIGRATE_DATABASE_URL` at it. Do not
silently accept an older major version or a build without pgvector, because
the migrations and embeddings work assume PG19 plus the `vector` extension.

The default path in this repo needs no one-click decision:

- Image: `pgvector/pgvector:1.0.0-pg19`, pinned by digest in
  `deploy/compose.yml`.
- Volume: `postgres-data`, never bind-mounted to a host directory.
- Init: the inline `init_roles` config in `deploy/compose.yml` is mounted at
  `/docker-entrypoint-initdb.d/00-init-roles.sh` (the same bootstrap as
  `deploy/init-roles.sh`) so a Coolify Compose service has no dependency on
  a repo checkout. It runs once at first volume creation and creates the
  `vector` extension plus the `oryn_desk_owner` and `oryn_desk_runtime`
  login roles (both `NOSUPERUSER`).
- Passwords come from `ORYN_DESK_OWNER_PASSWORD` and
  `ORYN_DESK_RUNTIME_PASSWORD`. Compose requires both to be set before deploy.
  Set real secrets before the first deploy. Changing them later requires
  `ALTER ROLE ... PASSWORD` on the live database; the init script does not
  rerun on an existing volume.

## Environment

Copy `deploy/coolify.env.example` values into the Coolify service
environment and replace every `change-me-*` placeholder. Keep secrets per
service where Coolify lets you scope them, and never commit a filled-in file.

Key variables:

- `DATABASE_URL`: runtime role `oryn_desk_runtime`. Compose builds this
  from `ORYN_DESK_RUNTIME_PASSWORD`; `serve` and `worker` use it and do not
  receive the owner credentials.
- `MIGRATE_DATABASE_URL`: owner role `oryn_desk_owner`. Compose builds the
  `migrate` service's `DATABASE_URL` from `ORYN_DESK_OWNER_PASSWORD`. The
  owner is not a superuser and only runs migrations. Keep
  `MIGRATE_DATABASE_URL` in env files for direct binary runs.
- `ORYN_DESK_IMAGE`: required, with no default in `deploy/compose.yml`
  (`${ORYN_DESK_IMAGE:?set ORYN_DESK_IMAGE}`). Use an immutable git SHA tag
  or digest. Staging runs a pinned SHA tag (for example
  `ghcr.io/wari-sul/oryn-desk:sha-f80cbde`).
- `APP_ENV`: defaults to `staging` in Compose. Set `production` in production.
  Startup then fails unless `LLM_API_KEY` is set, `COOKIE_SECURE=true`, and
  `MOCK_PMS_ENABLED=false`. The seed command refuses to run in production.
- `COOKIE_SECURE=true`: required behind HTTPS, and required in production.
- `MOCK_PMS_ENABLED`: leave `true` only for the demo staging install. Must be
  `false` in production so `/webhooks/pms/mock` returns 404.
- `MOCK_WEBHOOK_SECRET`: shared secret for signed mock webhooks on staging.
- `PMS_CREDENTIAL_KEY`: encryption key for stored PMS credentials.
- `LLM_BASE_URL`, `LLM_API_KEY`, `LLM_MODEL`: OpenAI-compatible provider
  settings. The DeepSeek defaults are `https://api.deepseek.com` and
  `deepseek-flash`. `LLM_API_KEY` is required in production; outside
  production an empty key selects the deterministic fake provider.
- `LLM_THINKING` (`enabled` or `disabled`, optional) and
  `LLM_REASONING_EFFORT` (`low`, `high`, or `max`, optional): DeepSeek
  thinking-mode controls. Invalid values fail startup in every environment.
  DeepSeek defaults to thinking enabled at `high`
  effort when both are unset. In thinking mode with tools, the provider
  passes `reasoning_content` back on subsequent tool rounds.

## Deploy steps

1. In Coolify, create a Service with the Docker Compose YAML from
   `deploy/compose.yml` (the live source copy is stored in Coolify, so update
   it there when the file changes).
2. Set every environment variable from the example file, with real secrets
   for Postgres, both database roles, the webhook secret, and the LLM key.
   `ORYN_DESK_IMAGE` is required (Compose has no default): set it to the git
   SHA tag pushed by CI.
3. Attach the public domain (for example `oryn-desk.orpheusai.app`) to the
   `serve` component. Coolify adds the Traefik router for port 8080 and
   provisions TLS.
4. Deploy. `postgres` starts first, `migrate` runs to completion
   (`restart: "no"`), then `serve` and `worker` start.
5. Verify from outside the host network:
   - `curl https://oryn-desk.orpheusai.app/healthz` returns `ok`.
   - `https://oryn-desk.orpheusai.app/login` loads the sign-in page.
6. Seed the demo owner only on staging. There is no seed service in the
   Compose file, so run the `seed` subcommand through the `migrate` service
   on the Compose network. The `migrate` service already has the owner
   `DATABASE_URL`; `DEMO_OWNER_EMAIL` and `DEMO_OWNER_PASSWORD` come from
   its environment. `store.Seed` refuses to run when `APP_ENV=production`,
   regardless of the password, because the fixture contains known demo
   credentials and property access codes.

   ```sh
   docker compose -f deploy/compose.yml run --rm migrate seed
   ```

   On a Coolify Service, run the same command from the service directory on
   the server (the `migrate` container is stopped after its first run; if the
   service is recreated, pass the owner URL and demo env explicitly).

Image updates: push a new image tag, set `ORYN_DESK_IMAGE` to that tag or
digest, and redeploy. `migrate` runs again before `serve` and `worker`
restart.

## Networking rules

- Postgres publishes no host ports. It is reachable only inside the Compose
  network.
- `/metrics` listens on `METRICS_ADDR` (default `127.0.0.1:9090`) inside the
  container. Never add a Traefik label or port mapping for it. Poll it from
  the host only through `docker exec` or the internal Docker network.
- `/healthz` is safe to expose: it returns only `ok` or `unavailable`.

## Backups: Coolify schedule and S3

Staging has a Coolify volume backup schedule on the `postgres-data` volume
(storage `bnveeqg7uwghhyjekvlo4kah`, service `oryn-desk`) at `0 2 * * *`,
enabled, with 7-day/7-copy local retention. The MCP hub does not expose S3
storage listing, so the S3 destination still needs to be attached in Coolify
(service storage backup settings) or via the API:

```
PUT /services/ckbpvhp8pqm6d2l98msmvzdk/storages/bnveeqg7uwghhyjekvlo4kah/backups
{"frequency":"0 2 * * *","enabled":true,"save_s3":true,
 "s3_storage_uuid":"<existing-coolify-s3-storage-uuid>",
 "disable_local_backup":false,"retention_amount_locally":7,
 "retention_days_locally":7}
```

For a custom dump-based backup, a daily Coolify scheduled command inside the
postgres container works too:

```sh
pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc -f /tmp/oryn-desk.dump
```

Keep at least the last 7 daily dumps and the last 4 weekly dumps, in a
bucket with versioning or object lock if available. A backup that has never
been restored is a hope, not a backup: run the drill below quarterly.

## Restore drill runbook

Run this drill on staging first, then in production during a maintenance
window. Steps 4 and 5 are destructive: confirm the dump file and target
database before running them.

1. Announce the window and stop traffic pumps: stop `serve` and `worker`
   from Coolify so no new jobs or logins land during the restore.
2. Take a fresh `pg_dump` of the current database and copy it to S3 as the
   pre-restore snapshot.
3. Download the dump you intend to restore and verify it reads back:
   `pg_restore --list oryn-desk.dump` should list schema objects.
4. Recreate the target database empty on a cluster where the roles from
   `deploy/init-roles.sh` already exist (roles are cluster-global, so they
   are present on any database in this cluster). Run this as the Postgres
   bootstrap superuser (`$POSTGRES_USER`, inside the `postgres` container
   or via `docker compose -f deploy/compose.yml exec postgres ...`):

   ```sh
   psql -U "$POSTGRES_USER" -d postgres \
     -c "DROP DATABASE IF EXISTS oryn_desk;" \
     -c "CREATE DATABASE oryn_desk OWNER oryn_desk_owner;"
   ```

5. Restore into the empty target database as `$POSTGRES_USER`, without
   the owner-stripping or privilege-stripping `pg_restore` options and
   without clean mode:

   ```sh
   pg_restore -h postgres -U "$POSTGRES_USER" -d oryn_desk oryn-desk.dump
   ```

   Restoring as the non-superuser `oryn_desk_owner` fails because the
   owner cannot drop or recreate the `vector` extension. The
   owner-stripping and privilege-stripping options are also wrong here:
   they would strip
   `OWNER TO oryn_desk_system` from the seven `SECURITY DEFINER`
   functions and drop the `oryn_desk_app` grants and revokes recorded in
   the dump. The superuser restore preserves owners, grants, and the
   extension exactly as dumped.
6. Run the one-shot migration as the owner to reach the current schema:

   ```sh
   docker compose -f deploy/compose.yml run --rm migrate
   ```

7. Start `serve` and `worker`, then verify:
   - `curl https://desk.example.com/healthz` returns `ok`.
   - Sign in with a known owner account.
   - Open Inbox, Properties, and Settings; spot-check row counts against
     the pre-restore snapshot (for example `SELECT count(*) FROM properties`).
   - Run `scripts/e2e-smoke.sh` against staging (see below).
8. If verification fails, stop `serve` and `worker`, recreate the empty
   target database (step 4), restore the pre-restore snapshot from step 2
   with the same `pg_restore` command (step 5), and redeploy.

Record the date, dump file, operator, and verification results in the team
runbook each time the drill runs.

## Smoke test

After a deploy, run the end-to-end script from a machine that can reach the
staging domain. CI runs it with `METRICS_URL=http://127.0.0.1:9090` against
the internal metrics port. For a remote smoke that cannot reach the internal
metrics port, set `SKIP_METRICS=1` (which only skips the metrics assertion;
public `/metrics` must still return 404):

```sh
BASE_URL=https://oryn-desk.orpheusai.app \
SKIP_METRICS=1 \
OWNER_EMAIL=owner@demo.oryn.local \
OWNER_PASSWORD='...' \
MOCK_WEBHOOK_SECRET='...' \
  scripts/e2e-smoke.sh
```

The script checks `/healthz` and `/metrics` (unless skipped), logs in, sends
a signed mock webhook, polls the inbox for the draft, approves and sends it,
sends an escalation webhook and checks the action item, runs the sandbox eval
and requires no failing cases, logs out, and verifies the authenticated pages
redirect afterwards. It requires `MOCK_PMS_ENABLED=true` on the target.

Smoke threads are fixed (`smoke-thread`, `smoke-thread-esc`) with a fresh
message id per run, so repeated staging runs reuse two conversations instead
of piling up duplicates (issue #35). When `psql` and `DATABASE_URL` are
available (CI), the script also deletes prior smoke conversations for the
mock tenant before starting; set `SMOKE_DB_CLEANUP=false` to skip that.

Staging deploy record (updated 2026-12-16): Coolify project ORYN, service
`oryn-desk` (`ckbpvhp8pqm6d2l98msmvzdk`), domain
`https://oryn-desk.orpheusai.app`, image
`ghcr.io/wari-sul/oryn-desk:sha-1352bb8`. Provider settings on staging:
`LLM_BASE_URL=https://api.deepseek.com`, `LLM_MODEL=deepseek-flash`,
`LLM_THINKING=enabled`, `LLM_REASONING_EFFORT=high`. Migration 0002 applied
during the PRC deploy. The daily 02:00 UTC Coolify volume backup schedule is
enabled on `postgres-data` (7 days, 7 copies local). A local volume snapshot
is not a substitute for the restore drill: before production, schedule an
off-host `pg_dump -Fc` upload to S3 and execute the runbook below once.

## Troubleshooting

- `migrate` fails with role or password errors: the init script ran only at
  first volume creation. Fix passwords with `ALTER ROLE` on the live
  database, or recreate the volume on a fresh staging install.
- `serve` crash-loops waiting for `migrate`: check the `migrate` logs in
  Coolify first; `serve` depends on `service_completed_successfully`.
- Login loops back to the sign-in page: confirm `COOKIE_SECURE=true`
  matches the HTTPS domain and that Traefik forwards the real scheme.
- Postgres will not start after an image change: check the pinned
  `pgvector/pgvector:1.0.0-pg19` digest in `deploy/compose.yml` and the
  container logs before touching the `postgres-data` volume. Never delete
  the volume to fix a boot problem without a verified dump.
