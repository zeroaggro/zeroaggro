-- The fleet version check (issue #115 slice 3, ADR 0013). Expand-only: a
-- relay that predates these columns ignores them.
--
-- update_status_json is the last accepted heartbeat's update status
-- (protocol.UpdateStatus as JSON, '' when the heartbeat had none or before
-- this release); protocol_version is that batch's wire protocol version (0:
-- not known yet). An unreadable stored status reads as none
-- (protocol.DecodeStoredUpdateStatus).
ALTER TABLE agents ADD COLUMN update_status_json TEXT NOT NULL DEFAULT '' CHECK (length(update_status_json) <= 4096);
ALTER TABLE agents ADD COLUMN protocol_version INTEGER NOT NULL DEFAULT 0 CHECK (protocol_version >= 0);
-- The relay's last authenticated 426 refusal of the agent (ADR 0002 §8):
-- when, the refused protocol version and the relay's minimum. NULL / 0
-- without one; an accepted batch clears it. Written only for an agent that
-- already has a row and at most once a minute (store.RecordRefusal).
ALTER TABLE agents ADD COLUMN refused_at TEXT;
ALTER TABLE agents ADD COLUMN refused_protocol INTEGER NOT NULL DEFAULT 0 CHECK (refused_protocol >= 0);
ALTER TABLE agents ADD COLUMN refused_min_protocol INTEGER NOT NULL DEFAULT 0 CHECK (refused_min_protocol >= 0);
