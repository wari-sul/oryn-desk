# Provenance

Patterns adapted from the sibling ORYN core repository (`orphis-agent-v2-backend`) at commit `0351b2ef381101193e7b8ba476da197adbf9eb5d`. This repo has its own Go module (`github.com/wari-sul/oryn-desk`); no module is shared. The reference repo was read only and never modified.

| ORYN Desk artifact | Source pattern (oryn-core @ 0351b2e) |
|---|---|
| `migrations/0001_init.sql` role provisioning (existence check, concurrent-creator tolerance, attribute fence), RLS enable/force loop, `tenant_isolation` policy with the `nullif(current_setting(...))` form, composite FKs, goose revokes | `migrations/0001_init.sql` |
| `desk_claim_jobs` keyset-cursor claim (lock-free candidates, cursor loop, token fencing, lease validation) | `migrations/0007_queue_claim_locking.sql` (supersedes `0003_queue_claim.sql`) |
| `internal/store` pool fencing (`SET ROLE` on connect), transaction-local tenant scoping, `WithTenantLockTimeout`, goose provider | `internal/store/store.go` |
| `internal/store/storetest` throwaway databases under superuser and non-superuser owners, never skipping when Postgres is unreachable | `internal/store/storetest/storetest.go` |
| `internal/queue` consumer shape: `Enqueue` with per-tenant dedupe, handler savepoint semantics, `Snooze`/`Permanent`, backoff, graceful `Wait` | `internal/queue/queue.go` (rewritten compactly with native SQL; no sqlc) |
| `internal/events` Prometheus text registry and histogram/counter implementation | `internal/obs/metrics.go` (rewritten compactly, no client library) |
| Seed idempotency approach (fixed IDs, `ON CONFLICT DO NOTHING`, owner connection with tenant scope set) | `internal/store/seed.go` |

Everything else (schema for the STR vertical, lane interfaces, web scaffold, deploy and CI) is new in this repo.
