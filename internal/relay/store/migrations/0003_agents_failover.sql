-- What the agent's last heartbeat said about failover (issue #62), so the
-- Dead-Man's-Switch startup grace can wait for an agent that failed over
-- away from this relay while it was down.
-- recovery_probe_sec is heartbeat.recovery_probe_sec (0: not reported, i.e.
-- no fallback or an older agent). active_endpoint is
-- heartbeat.active_endpoint ('' on batches to the agent's primary and from
-- older agents; 'primary' or 'fallback' only when this relay is the
-- agent's fallback).
ALTER TABLE agents ADD COLUMN recovery_probe_sec INTEGER NOT NULL DEFAULT 0 CHECK (recovery_probe_sec >= 0);
ALTER TABLE agents ADD COLUMN active_endpoint TEXT NOT NULL DEFAULT '' CHECK (active_endpoint IN ('', 'primary', 'fallback'));
