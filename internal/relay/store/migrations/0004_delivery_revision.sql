-- Delivery leases (issue #35 slice 2): the engine calls Telegram outside the
-- scope lock, holding an in-memory lease on the row instead. revision counts
-- the writes that changed the row's pending action or notify flag, so a
-- lease can tell at commit whether the row changed while the call was in
-- flight. Leases are not persisted; existing rows start at 0.
ALTER TABLE sink_messages ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
