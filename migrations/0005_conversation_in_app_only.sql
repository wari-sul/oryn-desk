-- 0005_conversation_in_app_only: explicit local delivery marker for test chats.

-- +goose Up

ALTER TABLE conversations
    ADD COLUMN in_app_only boolean NOT NULL DEFAULT false;

-- Backfill existing test conversations from the link table, not from the
-- channel value, so channel can carry the booking source instead.
ALTER TABLE conversations NO FORCE ROW LEVEL SECURITY;
ALTER TABLE test_chat_links NO FORCE ROW LEVEL SECURITY;
UPDATE conversations c
SET in_app_only = true
FROM test_chat_links l
WHERE l.tenant_id = c.tenant_id
  AND l.conversation_id = c.id;
ALTER TABLE test_chat_links FORCE ROW LEVEL SECURITY;
ALTER TABLE conversations FORCE ROW LEVEL SECURITY;

-- +goose Down

ALTER TABLE conversations DROP COLUMN in_app_only;
