-- 0006_property_hold_topics: per-property "Always ask me first" hold topics.

-- +goose Up

ALTER TABLE properties
    ADD COLUMN hold_topics text[] NOT NULL DEFAULT '{}'
        CHECK (hold_topics <@ ARRAY['early_late', 'pricing_fees', 'pets', 'cancellation']::text[]);

-- +goose Down

ALTER TABLE properties
    DROP COLUMN hold_topics;
