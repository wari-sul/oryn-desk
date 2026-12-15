# AGENTS.md - ORYN Desk

Canonical agent instructions for this repo. Read this file before changing code, docs, or infrastructure.

## What this repo is

**ORYN Desk** is an AI guest-messaging and operations platform for short-term rental (STR) hosts and property managers. It is a dedicated vertical, not the social-commerce flow of ORYN core.

The build plan and current execution brief live in `KICKOFF.md` (and `docs/DESIGN.md` once the foundation card lands).

## Current build mode

- Target: a 24-hour greenfield MVP with 8 parallel `fixer-muse` implementation agents.
- Repo stays public during the build for free GitHub Actions minutes. Do not add a LICENSE file yet; the user will make it private after implementation.
- Foundational scaffold lands first on `main`; every implementation lane then ships a PR from its own worktree/branch.
- Keep one lane's edits inside its owned directories. Do not rewrite another lane's contracts or tests silently.

## Stack and dependencies

- Go on the same broad stack as oryn-core: PostgreSQL with RLS, Postgres-backed jobs queue, Go templates + HTMX + Tabler, one image deployable on Coolify.
- PMS work is **mock-first** with a clean `PMSAdapter` interface. A real Hostaway adapter is P1.
- LLM calls use an **OpenAI-compatible API** (DeepSeek defaults, env-configurable). Keep a deterministic fake provider for tests and CI.
- Deployment target is **Coolify self-hosted Docker Compose** with Coolify-managed TLS/proxy. Never expose Postgres publicly.
- **Use latest stable releases.** Verify official release pages or GitHub releases when you add or pin a dependency or image. Do not copy stale pins from other repos without checking.
- Record every new dependency in the PR body. Pin Docker images by digest where practical.

## Code and docs style

- **Do not use em dashes** in code comments, docs, commit messages, PR bodies, PR comments, or issue comments. Use commas, colons, or hyphens instead.
- **Keep code comments short and sparse.** Comment only non-obvious intent, constraints, or invariants. Do not write long explanatory paragraphs, narrate obvious code, or add comments that restate the implementation.
- No AI attribution footers, "Generated with ..." lines, or `Co-Authored-By` trailers in commits, PRs, or comments.
- Commit as `wari-sul` (existing repo git config is `wari-sul <108047621+wari-sul@users.noreply.github.com>`).

## Correctness and security rules

- Every tenant table has `tenant_id NOT NULL`, RLS enabled and forced, and a policy based on the current tenant setting. All app queries run under `WithTenant` or inside a tenant-scoped transaction. Cross-tenant access only through an explicit safe definer function if really needed. Add tests proving tenant isolation.
- Facts come from code, property knowledge, and reservation data, never invented by the LLM. The LLM never sets commerce or reservation state directly.
- Hard-escalation categories (complaints, damage, refunds, safety, access problems) are enforced in code, not only in prompts.
- Door codes, Wi-Fi credentials, and access details are released only for confirmed reservations inside the configured pre-check-in window.
- Add a guardrail for ungrounded numeric, time, price, and code claims.
- Never commit secrets. Use env vars only. Never log credentials or guest PII.
- Add tests for new or fixed behavior. For critical guards, do a compiling mutation check where practical. Never weaken or skip a test to get green.

## Workflow and evidence

- Run `git log --oneline origin/main..HEAD` before every push and confirm only intended commits are included.
- Before any push, run the checks relevant to your change. Prefer GitHub Actions for authoritative test runs; wait for CI green on the latest commit before merging.
- PR body must list: Changed, Spec/design touched, Frozen interfaces touched, New dependencies, Tested (raw evidence), Review focus, Questions/decisions. Keep it concise.
- Squash merge with `gh pr merge <n> --squash --subject "<lane>: <summary> (#<n>)" --body "" --delete-branch`. Never use GitHub's default squash body.
- Clean up worktrees, branches, and Paseo workspaces after merge.
- If ambiguous, pick a sensible default, state it in the PR, and keep moving under the 24-hour target.

## Commands

```
make up        # start local Postgres (PG19 + pgvector) on localhost:15439
make migrate   # apply migrations (one-shot command in deploy)
make seed      # load demo/mock data
make test      # go vet ./... && go test -race -shuffle=on -count=1 ./...
make run       # serve dashboard/webhooks
make worker    # background sync/AI/send worker
```

Host without a Go toolchain: run commands in Docker (`golang:1.27.5-bookworm` image) with `-v /tmp/oryn-desk-gomod:/go/pkg/mod` and `flock /tmp/opencode/oryn-desk-heavy.lock` for heavy test runs. Never touch other repos' containers; local Postgres for this repo is `oryn-desk-pg19` on port 15439.
