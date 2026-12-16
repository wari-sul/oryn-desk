-- 0002_prc_context_schema: host tone inheritance and property knowledge uniqueness.

-- +goose Up

-- Host tone: an empty property tone inherits the tenant default from
-- tenants.settings->>'host_tone'. Rows written before this migration carry the
-- old column default, so treat that value as inheriting too. FORCE RLS is
-- lifted only inside this migration transaction (the owner then bypasses RLS)
-- and restored before commit.
ALTER TABLE properties ALTER COLUMN host_tone SET DEFAULT '';
ALTER TABLE properties NO FORCE ROW LEVEL SECURITY;
UPDATE properties SET host_tone = '' WHERE host_tone = 'warm_professional';
ALTER TABLE properties FORCE ROW LEVEL SECURITY;

-- One knowledge row per (tenant, property, source). Keep the oldest row when
-- duplicates already exist. FORCE RLS is lifted only inside this migration
-- transaction (the owner then bypasses RLS) and restored before commit.
ALTER TABLE property_knowledge NO FORCE ROW LEVEL SECURITY;
DELETE FROM property_knowledge pk
USING property_knowledge keep
WHERE pk.tenant_id = keep.tenant_id
  AND pk.property_id = keep.property_id
  AND pk.source = keep.source
  AND (keep.created_at, keep.id) < (pk.created_at, pk.id);
ALTER TABLE property_knowledge
    ADD CONSTRAINT property_knowledge_tenant_property_source_key
    UNIQUE (tenant_id, property_id, source);
ALTER TABLE property_knowledge FORCE ROW LEVEL SECURITY;

-- +goose Down
-- The host_tone backfill is not reversed: '' keeps meaning "inherit" and
-- resolves to warm_professional when no tenant default is set.
ALTER TABLE property_knowledge
    DROP CONSTRAINT property_knowledge_tenant_property_source_key;
ALTER TABLE properties ALTER COLUMN host_tone SET DEFAULT 'warm_professional';
