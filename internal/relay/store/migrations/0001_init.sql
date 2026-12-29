-- Issue occurrences. One row per (id, first_seen_at); resolved rows are
-- immutable history. At most one open row per id.
CREATE TABLE issues (
    id            TEXT NOT NULL,
    first_seen_at TEXT NOT NULL,
    project_id    TEXT NOT NULL,
    source_id     TEXT NOT NULL,
    stable_key    TEXT NOT NULL,
    severity      TEXT NOT NULL CHECK (severity IN ('info', 'warn', 'critical')),
    title         TEXT NOT NULL,
    detail        TEXT NOT NULL,
    url           TEXT NOT NULL,
    route_tags    TEXT NOT NULL, -- JSON array of strings, sorted
    status        TEXT NOT NULL CHECK (status IN ('open', 'resolved')),
    last_seen_at  TEXT NOT NULL,
    resolved_at   TEXT,
    PRIMARY KEY (id, first_seen_at),
    CHECK ((status = 'open' AND resolved_at IS NULL) OR (status = 'resolved' AND resolved_at IS NOT NULL))
);
CREATE UNIQUE INDEX issues_one_open ON issues (id) WHERE status = 'open';
CREATE INDEX issues_scope_open ON issues (project_id, source_id) WHERE status = 'open';
CREATE INDEX issues_resolved ON issues (project_id, resolved_at) WHERE status = 'resolved';

-- Sources, bound to the agent that first claimed them (or created by the
-- receiver: receiver_owned = 1).
CREATE TABLE sources (
    project_id     TEXT NOT NULL,
    id             TEXT NOT NULL,
    agent_id       TEXT NOT NULL,
    enabled        INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    receiver_owned INTEGER NOT NULL DEFAULT 0 CHECK (receiver_owned IN (0, 1)),
    created_at     TEXT NOT NULL,
    PRIMARY KEY (project_id, id)
);
CREATE INDEX sources_agent ON sources (project_id, agent_id);

-- Heartbeat state per agent.
CREATE TABLE agents (
    id            TEXT PRIMARY KEY,
    hostname      TEXT NOT NULL,
    agent_version TEXT NOT NULL,
    os            TEXT NOT NULL,
    arch          TEXT NOT NULL,
    interval_sec  INTEGER NOT NULL,
    first_seen_at TEXT NOT NULL,
    last_seen_at  TEXT NOT NULL
);

-- Metric samples, deduplicated on (project, source, metric, time).
CREATE TABLE metrics (
    project_id  TEXT NOT NULL,
    source_id   TEXT NOT NULL,
    metric_name TEXT NOT NULL,
    time_us     INTEGER NOT NULL, -- Unix microseconds
    value       REAL NOT NULL,
    PRIMARY KEY (project_id, source_id, metric_name, time_us)
) WITHOUT ROWID;
CREATE INDEX metrics_time ON metrics (time_us);

-- Delivery state per (sink, occurrence): the live message and the coalesced
-- pending action.
CREATE TABLE sink_messages (
    sink_id         TEXT NOT NULL,
    issue_id        TEXT NOT NULL,
    first_seen_at   TEXT NOT NULL,
    project_id      TEXT NOT NULL,
    source_id       TEXT NOT NULL,
    external_msg_id TEXT NOT NULL DEFAULT '',
    posted_at       TEXT, -- NULL while there is no message
    pending_action  TEXT NOT NULL DEFAULT '' CHECK (pending_action IN ('', 'open', 'update', 'resolve')),
    pending_notify  INTEGER NOT NULL DEFAULT 0 CHECK (pending_notify IN (0, 1)),
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TEXT, -- NULL = due now
    last_error      TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (sink_id, issue_id, first_seen_at),
    FOREIGN KEY (issue_id, first_seen_at) REFERENCES issues (id, first_seen_at) ON DELETE CASCADE,
    CHECK ((external_msg_id = '') = (posted_at IS NULL))
);
CREATE INDEX sink_messages_occurrence ON sink_messages (issue_id, first_seen_at);
CREATE INDEX sink_messages_pending ON sink_messages (project_id, source_id) WHERE pending_action <> '';
