-- The target of each configured sink (issue #144 slice 7, PR #165 review 1
-- P2-1): a hex SHA-256 fingerprint of where its messages go (Telegram API
-- base URL + bot ID + chat, webhook URL, email sender + recipients), never
-- of a secret. When a sink keeps its ID but its fingerprint changes, the
-- relay forgets that sink's sink_messages rows at startup (RetainSinks), so
-- it never edits or deletes a message ID of the old target on the new one.
-- A sink without a row here (the first start after this migration) has its
-- fingerprint recorded and keeps its rows.
CREATE TABLE sink_targets (
    sink_id     TEXT PRIMARY KEY,
    fingerprint TEXT NOT NULL
);
