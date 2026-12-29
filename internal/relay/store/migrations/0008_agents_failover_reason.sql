-- Why the agent failed over to this relay (issue #115, ADR 0002 §8): the
-- last batch's heartbeat.failover_reason ('' for an ordinary failover, on
-- every other stamp and from older agents). An open code, so no CHECK list:
-- a later agent may send a reason this release does not know, and the relay
-- treats it like ''. A change of reason ends the agent's fallback run
-- (store.RecordHeartbeat). The cloud-unreachable check skips an agent whose
-- reason is 'upgrade_required': its primary is reachable but refuses it.
-- Existing agents start with ''.
ALTER TABLE agents ADD COLUMN failover_reason TEXT NOT NULL DEFAULT '' CHECK (length(failover_reason) <= 32);
