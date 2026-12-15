-- 0001_init: core schema, roles, grants, RLS, definer functions.
-- Adapted from oryn-core 0001/0003/0007 patterns (see PROVENANCE.md).
-- No CREATE EXTENSION here: that needs superuser, see deploy/init-roles.sh.

-- +goose Up

-- Roles are cluster-global. Existence check first: CREATE ROLE checks the
-- CREATEROLE privilege before existence, and a non-superuser owner may lack it.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'oryn_desk_app') THEN
        BEGIN
            CREATE ROLE oryn_desk_app NOLOGIN NOSUPERUSER NOBYPASSRLS;
        EXCEPTION WHEN duplicate_object OR unique_violation THEN
            NULL;
        END;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'oryn_desk_app'
               AND (rolcanlogin OR rolsuper OR rolbypassrls)) THEN
        ALTER ROLE oryn_desk_app NOLOGIN NOSUPERUSER NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'oryn_desk_system') THEN
        BEGIN
            CREATE ROLE oryn_desk_system NOLOGIN NOSUPERUSER BYPASSRLS;
        EXCEPTION WHEN duplicate_object OR unique_violation THEN
            NULL;
        END;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'oryn_desk_system'
               AND (rolcanlogin OR rolsuper OR NOT rolbypassrls)) THEN
        ALTER ROLE oryn_desk_system NOLOGIN NOSUPERUSER BYPASSRLS;
    END IF;
END
$$;
-- +goose StatementEnd

ALTER DEFAULT PRIVILEGES REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;

CREATE TABLE tenants (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name        text NOT NULL,
    slug        text UNIQUE NOT NULL,
    settings    jsonb NOT NULL DEFAULT '{}',
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE users (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email              text UNIQUE NOT NULL,
    name               text NOT NULL,
    password_hash      text NOT NULL,
    is_platform_admin  bool NOT NULL DEFAULT false,
    created_at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE memberships (
    id          uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id   uuid NOT NULL REFERENCES tenants (id),
    user_id     uuid NOT NULL REFERENCES users (id),
    role        text NOT NULL CHECK (role IN ('owner', 'manager', 'agent')),
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, user_id),
    UNIQUE (tenant_id, id)
);

CREATE TABLE sessions (
    id          uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id   uuid NOT NULL REFERENCES tenants (id),
    user_id     uuid NOT NULL,
    token_hash  text NOT NULL UNIQUE,
    csrf_token  text NOT NULL DEFAULT '',
    expires_at  timestamptz NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, user_id) REFERENCES memberships (tenant_id, user_id)
);

CREATE TABLE integrations (
    id                      uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id               uuid NOT NULL REFERENCES tenants (id),
    provider                text NOT NULL CHECK (provider IN ('mock', 'hostaway')),
    external_account_id     text NOT NULL DEFAULT '',
    encrypted_credentials   bytea,
    webhook_secret_hash     text NOT NULL DEFAULT '',
    sync_cursor             jsonb NOT NULL DEFAULT '{}',
    status                  text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'paused', 'error')),
    last_synced_at          timestamptz,
    created_at              timestamptz NOT NULL DEFAULT now(),
    UNIQUE (provider, external_account_id),
    UNIQUE (tenant_id, id)
);

CREATE TABLE properties (
    id                         uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id                  uuid NOT NULL REFERENCES tenants (id),
    integration_id             uuid,
    external_id                text NOT NULL DEFAULT '',
    name                       text NOT NULL,
    address                    text NOT NULL DEFAULT '',
    timezone                   text NOT NULL DEFAULT 'UTC',
    check_in_time              text NOT NULL DEFAULT '15:00',
    check_out_time             text NOT NULL DEFAULT '11:00',
    pre_checkin_window_hours   int NOT NULL DEFAULT 24 CHECK (pre_checkin_window_hours >= 0),
    autopilot_enabled          bool NOT NULL DEFAULT false,
    host_tone                  text NOT NULL DEFAULT 'warm_professional',
    wifi_name                  text NOT NULL DEFAULT '',
    wifi_password              text NOT NULL DEFAULT '',
    door_code                  text NOT NULL DEFAULT '',
    access_instructions        text NOT NULL DEFAULT '',
    metadata                   jsonb NOT NULL DEFAULT '{}',
    created_at                 timestamptz NOT NULL DEFAULT now(),
    updated_at                 timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, external_id),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, integration_id) REFERENCES integrations (tenant_id, id)
);

CREATE TABLE property_knowledge (
    id           uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id    uuid NOT NULL REFERENCES tenants (id),
    property_id  uuid NOT NULL,
    source       text NOT NULL CHECK (source IN ('form', 'free_text', 'pms_import')),
    title        text NOT NULL DEFAULT '',
    fields       jsonb NOT NULL DEFAULT '{}',
    free_text    text NOT NULL DEFAULT '',
    updated_at   timestamptz NOT NULL DEFAULT now(),
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, property_id) REFERENCES properties (tenant_id, id)
);

CREATE TABLE guests (
    id          uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id   uuid NOT NULL REFERENCES tenants (id),
    external_id text NOT NULL DEFAULT '',
    name        text NOT NULL,
    email       text NOT NULL DEFAULT '',
    phone       text NOT NULL DEFAULT '',
    language    text NOT NULL DEFAULT 'en',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, external_id),
    UNIQUE (tenant_id, id)
);

CREATE TABLE reservations (
    id             uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id      uuid NOT NULL REFERENCES tenants (id),
    property_id    uuid NOT NULL,
    guest_id       uuid NOT NULL,
    external_id    text NOT NULL DEFAULT '',
    status         text NOT NULL CHECK (status IN ('inquiry', 'confirmed', 'checked_in', 'checked_out', 'cancelled')),
    check_in       timestamptz,
    check_out      timestamptz,
    source         text NOT NULL DEFAULT '',
    total_amount   numeric(12, 2) NOT NULL DEFAULT 0 CHECK (total_amount >= 0),
    currency       text NOT NULL DEFAULT 'USD',
    guest_count    int NOT NULL DEFAULT 1 CHECK (guest_count > 0),
    raw            jsonb NOT NULL DEFAULT '{}',
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, external_id),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, property_id) REFERENCES properties (tenant_id, id),
    FOREIGN KEY (tenant_id, guest_id) REFERENCES guests (tenant_id, id)
);

CREATE TABLE conversations (
    id                  uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id           uuid NOT NULL REFERENCES tenants (id),
    property_id         uuid,
    guest_id            uuid,
    reservation_id      uuid,
    integration_id      uuid,
    external_thread_id  text,
    channel             text NOT NULL DEFAULT 'mock',
    status              text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'escalated', 'closed')),
    last_message_at     timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, external_thread_id),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, property_id) REFERENCES properties (tenant_id, id),
    FOREIGN KEY (tenant_id, guest_id) REFERENCES guests (tenant_id, id),
    FOREIGN KEY (tenant_id, reservation_id) REFERENCES reservations (tenant_id, id),
    FOREIGN KEY (tenant_id, integration_id) REFERENCES integrations (tenant_id, id)
);

CREATE TABLE messages (
    id               uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id        uuid NOT NULL REFERENCES tenants (id),
    conversation_id  uuid NOT NULL,
    external_id      text,
    direction        text NOT NULL CHECK (direction IN ('inbound', 'outbound')),
    author           text NOT NULL CHECK (author IN ('guest', 'ai', 'host')),
    body             text NOT NULL DEFAULT '',
    language         text NOT NULL DEFAULT 'en',
    status           text NOT NULL DEFAULT 'received' CHECK (status IN ('received', 'queued', 'sent', 'failed')),
    idempotency_key  text,
    sent_at          timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, external_id),
    UNIQUE (tenant_id, idempotency_key),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id)
);

CREATE TABLE drafts (
    id                  uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id           uuid NOT NULL REFERENCES tenants (id),
    conversation_id     uuid NOT NULL,
    trigger_message_id  uuid,
    body                text NOT NULL DEFAULT '',
    model               text NOT NULL DEFAULT '',
    language            text NOT NULL DEFAULT 'en',
    status              text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'approved', 'sent', 'rejected')),
    escalated           bool NOT NULL DEFAULT false,
    escalation_category text NOT NULL DEFAULT '',
    guardrail_tripped   bool NOT NULL DEFAULT false,
    created_by          text NOT NULL DEFAULT 'ai',
    approved_by_user_id uuid REFERENCES users (id),
    sent_message_id     uuid,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id),
    FOREIGN KEY (tenant_id, trigger_message_id) REFERENCES messages (tenant_id, id),
    FOREIGN KEY (tenant_id, sent_message_id) REFERENCES messages (tenant_id, id)
);

CREATE TABLE action_items (
    id              uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id       uuid NOT NULL REFERENCES tenants (id),
    conversation_id uuid,
    reservation_id  uuid,
    property_id     uuid,
    kind            text NOT NULL,
    title           text NOT NULL,
    details         text NOT NULL DEFAULT '',
    priority        text NOT NULL DEFAULT 'normal' CHECK (priority IN ('low', 'normal', 'high', 'urgent')),
    status          text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'done', 'escalated')),
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id),
    FOREIGN KEY (tenant_id, reservation_id) REFERENCES reservations (tenant_id, id),
    FOREIGN KEY (tenant_id, property_id) REFERENCES properties (tenant_id, id)
);

CREATE TABLE ai_turns (
    id                      uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id               uuid NOT NULL REFERENCES tenants (id),
    conversation_id         uuid,
    sandbox                 bool NOT NULL DEFAULT false,
    trigger_message_id      uuid,
    request                 jsonb NOT NULL DEFAULT '{}',
    response                jsonb NOT NULL DEFAULT '{}',
    model                   text NOT NULL DEFAULT '',
    latency_ms              int,
    prompt_tokens           int,
    completion_tokens       int,
    guardrail               jsonb NOT NULL DEFAULT '{}',
    escalated               bool NOT NULL DEFAULT false,
    escalation_category     text NOT NULL DEFAULT '',
    created_at              timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id),
    FOREIGN KEY (tenant_id, trigger_message_id) REFERENCES messages (tenant_id, id)
);

CREATE TABLE audit_log (
    id              uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id       uuid NOT NULL REFERENCES tenants (id),
    actor_user_id   uuid REFERENCES users (id),
    action          text NOT NULL,
    target          text NOT NULL DEFAULT '',
    metadata        jsonb NOT NULL DEFAULT '{}',
    created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE jobs (
    id            bigserial PRIMARY KEY,
    tenant_id     uuid NOT NULL REFERENCES tenants (id),
    kind          text NOT NULL,
    payload       jsonb NOT NULL DEFAULT '{}',
    dedupe_key    text,
    run_at        timestamptz NOT NULL DEFAULT now(),
    status        text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'dead')),
    attempts      int NOT NULL DEFAULT 0,
    locked_by     text,
    locked_at     timestamptz,
    lease_until   timestamptz,
    claim_token   uuid,
    last_error    text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT jobs_running_has_lease CHECK (status <> 'running' OR lease_until IS NOT NULL),
    CONSTRAINT jobs_tenant_dedupe_key UNIQUE (tenant_id, dedupe_key)
);

CREATE INDEX jobs_kind_status_run_at_idx ON jobs (kind, status, run_at, id);
CREATE INDEX jobs_running_lease_idx ON jobs (kind, lease_until, id) WHERE status = 'running';

ALTER TABLE tenants ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenants FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON tenants
    USING (id = nullif(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (id = nullif(current_setting('app.tenant_id', true), '')::uuid);

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY[
        'memberships', 'sessions', 'integrations', 'properties', 'property_knowledge',
        'guests', 'reservations', 'conversations', 'messages', 'drafts',
        'action_items', 'ai_turns', 'audit_log', 'jobs'
    ] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format(
            'CREATE POLICY tenant_isolation ON %I '
            'USING (tenant_id = nullif(current_setting(''app.tenant_id'', true), '''')::uuid) '
            'WITH CHECK (tenant_id = nullif(current_setting(''app.tenant_id'', true), '''')::uuid)',
            t);
    END LOOP;
END
$$;
-- +goose StatementEnd

GRANT USAGE ON SCHEMA public TO oryn_desk_app;
GRANT USAGE, CREATE ON SCHEMA public TO oryn_desk_system;
GRANT SELECT, UPDATE ON tenants TO oryn_desk_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON
    memberships, sessions, integrations, properties, property_knowledge,
    guests, reservations, conversations, messages, drafts,
    action_items, jobs
    TO oryn_desk_app;
GRANT SELECT, INSERT ON ai_turns, audit_log TO oryn_desk_app;
GRANT USAGE, SELECT ON SEQUENCE jobs_id_seq TO oryn_desk_app;
REVOKE ALL ON users FROM oryn_desk_app;
REVOKE ALL ON goose_db_version FROM oryn_desk_app;
REVOKE ALL ON SEQUENCE goose_db_version_id_seq FROM oryn_desk_app;

GRANT SELECT ON users, memberships, sessions, integrations, tenants TO oryn_desk_system;
GRANT SELECT, UPDATE ON jobs TO oryn_desk_system;

-- +goose StatementBegin
CREATE FUNCTION public.desk_auth_lookup_user(p_email text)
RETURNS TABLE (user_id uuid, email text, name text, password_hash text, is_platform_admin bool)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    RETURN QUERY
    SELECT u.id, u.email, u.name, u.password_hash, u.is_platform_admin
    FROM public.users u
    WHERE lower(u.email) = lower(p_email);
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.desk_auth_list_memberships(p_user_id uuid)
RETURNS TABLE (membership_id uuid, tenant_id uuid, tenant_name text, tenant_slug text, role text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    RETURN QUERY
    SELECT m.id, m.tenant_id, t.name, t.slug, m.role
    FROM public.memberships m
    JOIN public.tenants t ON t.id = m.tenant_id
    WHERE m.user_id = p_user_id;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.desk_auth_lookup_session(p_token_hash text)
RETURNS TABLE (session_id uuid, tenant_id uuid, tenant_name text, tenant_slug text, user_id uuid, user_email text, user_name text, role text, is_platform_admin bool, csrf_token text, expires_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    RETURN QUERY
    SELECT s.id, s.tenant_id, t.name, t.slug, s.user_id, u.email, u.name, m.role, u.is_platform_admin, s.csrf_token, s.expires_at
    FROM public.sessions s
    JOIN public.memberships m ON m.tenant_id = s.tenant_id AND m.user_id = s.user_id
    JOIN public.users u ON u.id = s.user_id
    JOIN public.tenants t ON t.id = s.tenant_id
    WHERE s.token_hash = p_token_hash AND s.expires_at > now();
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.desk_list_tenant_members()
RETURNS TABLE (membership_id uuid, user_id uuid, email text, name text, role text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    v_tenant uuid := nullif(current_setting('app.tenant_id', true), '')::uuid;
BEGIN
    RETURN QUERY
    SELECT m.id, m.user_id, u.email, u.name, m.role
    FROM public.memberships m
    JOIN public.users u ON u.id = m.user_id
    WHERE m.tenant_id = v_tenant;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.desk_resolve_integration(p_provider text, p_external_account_id text)
RETURNS TABLE (integration_id uuid, tenant_id uuid, provider text, external_account_id text, status text, webhook_secret_hash text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    RETURN QUERY
    SELECT i.id, i.tenant_id, i.provider, i.external_account_id, i.status, i.webhook_secret_hash
    FROM public.integrations i
    WHERE i.provider = p_provider AND i.external_account_id = p_external_account_id;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.desk_list_active_integrations(p_provider text)
RETURNS TABLE (integration_id uuid, tenant_id uuid, external_account_id text, status text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    RETURN QUERY
    SELECT i.id, i.tenant_id, i.external_account_id, i.status
    FROM public.integrations i
    WHERE i.provider = p_provider AND i.status = 'active';
END
$$;
-- +goose StatementEnd

-- Keyset-cursor claim adapted from oryn-core 0007. Returns ids/tokens only.
-- +goose StatementBegin
CREATE FUNCTION public.desk_claim_jobs(p_kind text, p_worker text, p_max_jobs integer, p_lease interval)
RETURNS TABLE (job_id bigint, job_tenant_id uuid, job_attempts integer, job_claim_token uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    n integer := least(greatest(p_max_jobs, 1), 1000);
    v_need integer := n;
    v_claimed_ids bigint[] := ARRAY[]::bigint[];
    v_q_run_at timestamptz;
    v_q_id bigint;
    v_e_lease timestamptz;
    v_e_id bigint;
    v_pass_need integer;
    v_q_count integer;
    v_q_last_run_at timestamptz;
    v_q_last_id bigint;
    v_e_count integer;
    v_e_last_lease timestamptz;
    v_e_last_id bigint;
    v_pass_ids bigint[];
    v_got integer;
BEGIN
    IF p_lease IS NULL OR p_lease <= interval '0' OR p_lease > interval '1 day' THEN
        RAISE EXCEPTION 'desk_claim_jobs: lease must be positive and at most 1 day' USING ERRCODE = '22023';
    END IF;
    IF p_worker IS NULL OR p_worker = '' THEN
        RAISE EXCEPTION 'desk_claim_jobs: worker is required' USING ERRCODE = '22023';
    END IF;
    WHILE v_need > 0 LOOP
        v_pass_need := v_need;
        WITH due_queued AS (
            SELECT q.id, q.run_at
            FROM public.jobs q
            WHERE q.kind = p_kind AND q.status = 'queued' AND q.run_at <= now()
              AND (v_q_run_at IS NULL OR (q.run_at, q.id) > (v_q_run_at, v_q_id))
            ORDER BY q.run_at, q.id
            LIMIT v_pass_need
        ), due_expired AS (
            SELECT r.id, r.run_at, r.lease_until
            FROM public.jobs r
            WHERE r.kind = p_kind AND r.status = 'running' AND r.lease_until < now()
              AND (v_e_lease IS NULL OR (r.lease_until, r.id) > (v_e_lease, v_e_id))
            ORDER BY r.lease_until, r.id
            LIMIT v_pass_need
        ), candidates AS (
            SELECT id, run_at FROM due_queued UNION ALL SELECT id, run_at FROM due_expired
        ), locked AS (
            SELECT j.id, j.run_at
            FROM public.jobs j
            JOIN candidates c ON c.id = j.id
            WHERE (j.status = 'queued' AND j.run_at <= now())
               OR (j.status = 'running' AND j.lease_until < now())
            ORDER BY j.run_at, j.id
            LIMIT v_pass_need
            FOR UPDATE OF j SKIP LOCKED
        ), claimed AS (
            UPDATE public.jobs j
            SET status = 'running', locked_by = p_worker, locked_at = now(),
                lease_until = now() + p_lease, attempts = j.attempts + 1,
                claim_token = gen_random_uuid()
            FROM locked
            WHERE j.id = locked.id
              AND ((j.status = 'queued' AND j.run_at <= now())
                   OR (j.status = 'running' AND j.lease_until < now()))
            RETURNING j.id, j.run_at
        ), q_last AS (
            SELECT q.run_at, q.id FROM due_queued q ORDER BY q.run_at DESC, q.id DESC LIMIT 1
        ), e_last AS (
            SELECT r.lease_until, r.id FROM due_expired r ORDER BY r.lease_until DESC, r.id DESC LIMIT 1
        )
        SELECT
            (SELECT count(*)::integer FROM due_queued),
            (SELECT run_at FROM q_last), (SELECT id FROM q_last),
            (SELECT count(*)::integer FROM due_expired),
            (SELECT lease_until FROM e_last), (SELECT id FROM e_last),
            (SELECT array_agg(c.id ORDER BY c.run_at, c.id) FROM claimed c)
        INTO v_q_count, v_q_last_run_at, v_q_last_id,
             v_e_count, v_e_last_lease, v_e_last_id, v_pass_ids;
        v_got := coalesce(array_length(v_pass_ids, 1), 0);
        IF v_got > 0 THEN
            v_claimed_ids := v_claimed_ids || v_pass_ids;
        END IF;
        v_need := v_need - v_got;
        EXIT WHEN v_need = 0;
        EXIT WHEN v_q_count < v_pass_need AND v_e_count < v_pass_need;
        IF v_q_count = v_pass_need THEN
            v_q_run_at := v_q_last_run_at;
            v_q_id := v_q_last_id;
        END IF;
        IF v_e_count = v_pass_need THEN
            v_e_lease := v_e_last_lease;
            v_e_id := v_e_last_id;
        END IF;
    END LOOP;
    IF coalesce(array_length(v_claimed_ids, 1), 0) > 0 THEN
        RETURN QUERY
        SELECT j.id, j.tenant_id, j.attempts, j.claim_token
        FROM public.jobs j
        WHERE j.id = ANY(v_claimed_ids)
        ORDER BY j.run_at, j.id;
    END IF;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION public.desk_auth_lookup_user(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.desk_auth_lookup_user(text) TO oryn_desk_app;
ALTER FUNCTION public.desk_auth_lookup_user(text) OWNER TO oryn_desk_system;
REVOKE ALL ON FUNCTION public.desk_auth_list_memberships(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.desk_auth_list_memberships(uuid) TO oryn_desk_app;
ALTER FUNCTION public.desk_auth_list_memberships(uuid) OWNER TO oryn_desk_system;
REVOKE ALL ON FUNCTION public.desk_auth_lookup_session(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.desk_auth_lookup_session(text) TO oryn_desk_app;
ALTER FUNCTION public.desk_auth_lookup_session(text) OWNER TO oryn_desk_system;
REVOKE ALL ON FUNCTION public.desk_list_tenant_members() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.desk_list_tenant_members() TO oryn_desk_app;
ALTER FUNCTION public.desk_list_tenant_members() OWNER TO oryn_desk_system;
REVOKE ALL ON FUNCTION public.desk_resolve_integration(text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.desk_resolve_integration(text, text) TO oryn_desk_app;
ALTER FUNCTION public.desk_resolve_integration(text, text) OWNER TO oryn_desk_system;
REVOKE ALL ON FUNCTION public.desk_list_active_integrations(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.desk_list_active_integrations(text) TO oryn_desk_app;
ALTER FUNCTION public.desk_list_active_integrations(text) OWNER TO oryn_desk_system;
REVOKE ALL ON FUNCTION public.desk_claim_jobs(text, text, integer, interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.desk_claim_jobs(text, text, integer, interval) TO oryn_desk_app;
ALTER FUNCTION public.desk_claim_jobs(text, text, integer, interval) OWNER TO oryn_desk_system;

-- +goose Down
DROP FUNCTION public.desk_claim_jobs(text, text, integer, interval);
DROP FUNCTION public.desk_list_active_integrations(text);
DROP FUNCTION public.desk_resolve_integration(text, text);
DROP FUNCTION public.desk_list_tenant_members();
DROP FUNCTION public.desk_auth_lookup_session(text);
DROP FUNCTION public.desk_auth_list_memberships(uuid);
DROP FUNCTION public.desk_auth_lookup_user(text);
DROP TABLE jobs, audit_log, ai_turns, action_items, drafts, messages,
    conversations, reservations, guests, property_knowledge, properties,
    integrations, sessions, memberships, users, tenants;
REVOKE USAGE, CREATE ON SCHEMA public FROM oryn_desk_system;
REVOKE USAGE ON SCHEMA public FROM oryn_desk_app;
-- Restores the built-in default (removes the pg_default_acl entry).
ALTER DEFAULT PRIVILEGES GRANT EXECUTE ON FUNCTIONS TO PUBLIC;
-- Roles are cluster-global and may serve other databases; they are not dropped.
