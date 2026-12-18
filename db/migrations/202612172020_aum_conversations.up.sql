-- Ask Aum conversations, saved per person and business (#903). A
-- conversation belongs to one membership: only that person, in that
-- business, can list, read, add to or delete it. It goes with the
-- membership, so removing the person from the business, deleting the
-- person or deleting the business deletes it. Conversations with no
-- activity for the retention period are purged (internal/aum/conversation).
CREATE TABLE aum_conversations (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title text NOT NULL DEFAULT '' CHECK (char_length(title) <= 120),
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    last_activity_at timestamptz NOT NULL DEFAULT NOW(),
    FOREIGN KEY (workspace_id, user_id) REFERENCES workspace_members(workspace_id, user_id) ON DELETE CASCADE,
    UNIQUE (workspace_id, user_id, id)
);
-- A person's list, newest activity first.
CREATE INDEX idx_aum_conversations_person ON aum_conversations(workspace_id, user_id, last_activity_at DESC, id DESC);
-- The retention purge.
CREATE INDEX idx_aum_conversations_activity ON aum_conversations(last_activity_at);

-- The messages carry the business and the person too, and reference the
-- conversation through both, so a message can never sit under another
-- person's or another business's conversation.
CREATE TABLE aum_conversation_messages (
    id bigserial PRIMARY KEY,
    conversation_id bigint NOT NULL,
    workspace_id bigint NOT NULL,
    user_id bigint NOT NULL,
    role text NOT NULL CHECK (role IN ('user', 'assistant')),
    body text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 12000),
    created_at timestamptz NOT NULL DEFAULT NOW(),
    FOREIGN KEY (workspace_id, user_id, conversation_id)
        REFERENCES aum_conversations(workspace_id, user_id, id) ON DELETE CASCADE
);
-- Reading a conversation in order, and the cascade from its row.
CREATE INDEX idx_aum_conversation_messages_conversation
    ON aum_conversation_messages(workspace_id, user_id, conversation_id, id);
