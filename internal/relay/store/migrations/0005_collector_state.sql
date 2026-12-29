-- Relay-local collectors (issue #52, ADR 0006): each collector's opaque
-- state (e.g. the last IMAP UID per folder), written after the reconcile of
-- the collector's source commits. state is the adapter's JSON;
-- collector_id is the configured collector ID, not a source ID. Rows of
-- collectors removed from the config are dropped at startup.
CREATE TABLE collector_state (
    collector_id TEXT PRIMARY KEY,
    state        TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);
