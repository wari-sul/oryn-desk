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

L0 foundation scaffold landed: Go module and binary (`serve`, `worker`, `migrate`, `seed`, `healthcheck`), PG19 schema with forced RLS and tenant isolation, Postgres job queue, frozen lane interfaces with stubs, Tabler/HTMX web scaffold, Coolify Compose deploy, and GitHub Actions CI. See `docs/DESIGN.md` for the architecture and `KICKOFF.md` for the lane plan.

## Quick start

```
cp .env.example .env
make up        # Postgres PG19 + pgvector on localhost:15439
make migrate
make seed
make run       # http://localhost:8080/healthz
make test
```

Deployment uses `deploy/compose.yml` on Coolify (see `docs/DESIGN.md`).
