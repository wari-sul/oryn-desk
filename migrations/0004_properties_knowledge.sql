-- 0004_properties_knowledge: manual properties, reply settings, knowledge
-- sections, and guest test-chat links.

-- +goose Up

ALTER TABLE properties
    ADD COLUMN door_code_mode text NOT NULL DEFAULT 'fixed'
        CHECK (door_code_mode IN ('fixed', 'phone_last4', 'none')),
    ADD COLUMN archived_at timestamptz,
    ADD COLUMN ai_replies_enabled boolean NOT NULL DEFAULT true,
    ADD COLUMN reply_instructions text NOT NULL DEFAULT '';

ALTER TABLE property_knowledge
    ADD COLUMN visibility text NOT NULL DEFAULT 'guest'
        CHECK (visibility IN ('guest', 'host')),
    ADD COLUMN position integer NOT NULL DEFAULT 0;

-- Sections are additional rows (source = 'section'), so the old one-row-per
-- source rule becomes a partial unique index over the legacy sources only.
ALTER TABLE property_knowledge DROP CONSTRAINT IF EXISTS property_knowledge_source_check;
ALTER TABLE property_knowledge
    ADD CONSTRAINT property_knowledge_source_check
    CHECK (source IN ('form', 'free_text', 'pms_import', 'section'));
ALTER TABLE property_knowledge
    DROP CONSTRAINT IF EXISTS property_knowledge_tenant_property_source_key;
CREATE UNIQUE INDEX property_knowledge_tenant_property_source_uidx
    ON property_knowledge (tenant_id, property_id, source)
    WHERE source <> 'section';

CREATE INDEX property_knowledge_tenant_property_position_idx
    ON property_knowledge (tenant_id, property_id, position, created_at, id);

CREATE TABLE test_chat_links (
    id                  uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    tenant_id           uuid NOT NULL REFERENCES tenants (id),
    property_id         uuid NOT NULL,
    guest_id            uuid NOT NULL,
    reservation_id      uuid NOT NULL,
    conversation_id     uuid NOT NULL,
    token_hash          text NOT NULL,
    expires_at          timestamptz NOT NULL,
    revoked_at          timestamptz,
    created_by_user_id  uuid REFERENCES users (id),
    created_at          timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    UNIQUE (token_hash),
    FOREIGN KEY (tenant_id, property_id) REFERENCES properties (tenant_id, id),
    FOREIGN KEY (tenant_id, guest_id) REFERENCES guests (tenant_id, id),
    FOREIGN KEY (tenant_id, reservation_id) REFERENCES reservations (tenant_id, id),
    FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id)
);

ALTER TABLE test_chat_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE test_chat_links FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON test_chat_links
    USING (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid);

GRANT SELECT, INSERT, UPDATE, DELETE ON test_chat_links TO oryn_desk_app;
GRANT SELECT ON test_chat_links TO oryn_desk_system;

-- Capability lookup by token hash. Only a live, unexpired link resolves, so
-- unknown, expired, and revoked tokens are indistinguishable to callers.
-- +goose StatementBegin
CREATE FUNCTION public.desk_testchat_lookup(p_token_hash text)
RETURNS TABLE (link_id uuid, tenant_id uuid, property_id uuid, guest_id uuid,
               reservation_id uuid, conversation_id uuid, expires_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    RETURN QUERY
    SELECT l.id, l.tenant_id, l.property_id, l.guest_id, l.reservation_id,
           l.conversation_id, l.expires_at
    FROM public.test_chat_links l
    WHERE l.token_hash = p_token_hash
      AND l.revoked_at IS NULL
      AND l.expires_at > now();
END
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION public.desk_testchat_lookup(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.desk_testchat_lookup(text) TO oryn_desk_app;
ALTER FUNCTION public.desk_testchat_lookup(text) OWNER TO oryn_desk_system;

-- +goose Down

REVOKE ALL ON FUNCTION public.desk_testchat_lookup(text) FROM oryn_desk_app;
DROP FUNCTION public.desk_testchat_lookup(text);
DROP TABLE test_chat_links;
DROP INDEX property_knowledge_tenant_property_position_idx;
DROP INDEX property_knowledge_tenant_property_source_uidx;
-- Section rows cannot satisfy the restored one-row-per-source constraint.
-- FORCE RLS is lifted only inside this migration transaction (the owner
-- then bypasses RLS) and restored before commit, as in 0002.
ALTER TABLE property_knowledge NO FORCE ROW LEVEL SECURITY;
DELETE FROM property_knowledge WHERE source = 'section';
ALTER TABLE property_knowledge FORCE ROW LEVEL SECURITY;
ALTER TABLE property_knowledge
    ADD CONSTRAINT property_knowledge_tenant_property_source_key
    UNIQUE (tenant_id, property_id, source);
ALTER TABLE property_knowledge
    DROP CONSTRAINT property_knowledge_source_check,
    ADD CONSTRAINT property_knowledge_source_check
    CHECK (source IN ('form', 'free_text', 'pms_import'));
ALTER TABLE property_knowledge
    DROP COLUMN position,
    DROP COLUMN visibility;
ALTER TABLE properties
    DROP COLUMN reply_instructions,
    DROP COLUMN ai_replies_enabled,
    DROP COLUMN archived_at,
    DROP COLUMN door_code_mode;
