-- The agent's current fallback run (issue #127): the first and the latest
-- batch with data (snapshots or metrics) stamped active_endpoint 'fallback'
-- since the run began. Heartbeat-only batches neither start nor extend a
-- run. Any other stamp ends it (store.RecordHeartbeat), and so does the
-- relay seeing the agent due for its Dead-Man's-Switch (EndFallbackRun).
-- The relay's cloud-unreachable check measures its grace on
-- fallback_data_at - fallback_since. NULL without a run; existing agents
-- start without one.
ALTER TABLE agents ADD COLUMN fallback_since TEXT;
ALTER TABLE agents ADD COLUMN fallback_data_at TEXT;
