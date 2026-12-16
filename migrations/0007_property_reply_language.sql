-- 0007_property_reply_language: reply in the guest's language or always in English.

-- +goose Up

ALTER TABLE properties
    ADD COLUMN reply_language text NOT NULL DEFAULT 'guest'
        CHECK (reply_language IN ('guest', 'en'));

-- +goose Down

ALTER TABLE properties
    DROP COLUMN reply_language;
