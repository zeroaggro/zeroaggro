-- The delivery status of each configured sink (issue #183), shown by
-- GET /api/v1/projects/{p}/sinks as api.SinkStatus. Expand-only: a relay
-- that predates the table ignores it.
--
-- Times are NULL until the first such outcome. last_error_kind is an
-- api.SinkErrorKind, never an error's text (which can name hosts and
-- recipients). held_until is the end of the hold a 429 asked for.
-- RetainSinks deletes the rows of removed and retargeted sinks.
CREATE TABLE sink_status (
	sink_id           TEXT PRIMARY KEY,
	last_delivered_at TEXT,
	last_error_at     TEXT,
	last_error_kind   TEXT NOT NULL DEFAULT '',
	held_until        TEXT
);
