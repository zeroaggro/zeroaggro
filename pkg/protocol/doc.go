// Package protocol is the ZeroAggro wire contract, version 1: the JSON an
// agent sends to a relay or the cloud (Batch), and the canonical Issue model
// that receivers store and serve. Agent, relay, cloud and the SPA's
// TypeScript types all follow this package. See
// docs/adr/0001-snapshot-ingest-protocol.md for the design rationale.
//
// # Ingest: Batch
//
// An agent POSTs one Batch per send interval:
//
//	{
//	  "version": 1,
//	  "sent_at": "2026-12-11T14:00:00Z",
//	  "heartbeat": {
//	    "agent_version": "0.1.0",
//	    "hostname": "home-server",
//	    "os": "linux",
//	    "arch": "amd64",
//	    "interval_sec": 60
//	  },
//	  "snapshots": [
//	    {
//	      "source_id": "src_github",
//	      "observed_at": "2026-12-11T13:59:58Z",
//	      "issues": [
//	        {
//	          "stable_key": "github:HomeWarden#pr-4",
//	          "severity": "warn",
//	          "title": "HomeWarden #4: bump vite",
//	          "detail": "Opened by dependabot 2d ago",
//	          "url": "https://github.com/example/HomeWarden/pull/4",
//	          "route_tags": ["ops"]
//	        }
//	      ]
//	    },
//	    { "source_id": "src_disk", "observed_at": "2026-12-11T13:59:59Z", "issues": [] }
//	  ],
//	  "metrics": [
//	    { "time": "2026-12-11T13:59:59Z", "source_id": "src_host", "metric_name": "cpu_usage_percent", "value": 12.5 }
//	  ]
//	}
//
// Fields:
//
//   - version (int, required): wire version, see the compatibility rule.
//   - sent_at (RFC3339 UTC, required): agent send time; informational.
//   - heartbeat (object, required): agent_version and hostname (required,
//     at most MaxHeartbeatFieldLen bytes), os and arch (optional, Go
//     GOOS/GOARCH names), interval_sec (required, 1..86400: the agent's send
//     interval in seconds, used to size Dead-Man's-Switch grace),
//     active_endpoint (optional, "primary" | "fallback", any other value is
//     rejected; see ActiveEndpoint). Every batch counts as a heartbeat.
//     active_endpoint is only set on batches sent to the agent's fallback
//     endpoint: "fallback" once the agent failed over, "primary" on a
//     heartbeat-only batch the primary accepted and the agent mirrored to
//     the fallback after the primary also accepted its snapshots (until
//     then the mirror says "fallback"). The fallback keeps every mirror as
//     liveness and on a "primary" one silently resolves that agent's
//     standing issues, which no snapshot will update any more. Batches to
//     the primary and from older agents omit it. failover_reason (optional
//     open code like update.state, only with active_endpoint "fallback"):
//     why the agent failed over when its primary is reachable but refuses
//     it, today "upgrade_required" (a 426, ADR 0002 §8); omitted for an
//     ordinary failover; receivers treat unknown reasons as ordinary.
//     recovery_probe_sec
//     (optional, 1..86400 when set): the agent's failover recovery probe
//     interval in whole seconds, sent only by agents with a fallback
//     endpoint; receivers wait at least that plus one interval after their
//     own restart before the Dead-Man's-Switch pages (api.DMSStartupGrace).
//     Omitted or 0 means not reported. update (optional object, omitted by
//     agents that predate it): the agent's self-update status (UpdateStatus,
//     ADR 0009) for display only: mode (required, "auto" | "notify" |
//     "off"), channel (optional, "stable" | "edge"), state (required, an
//     open code of [a-z0-9_], 1..MaxUpdateCodeLen bytes, e.g. "up_to_date",
//     "available", "rolled_back"; receivers show unknown states verbatim),
//     available_version and rolled_back_from (optional, at most
//     MaxUpdateVersionLen bytes of printable ASCII without spaces),
//     security_forced (optional bool), last_check_at (optional RFC3339 UTC),
//     last_error (optional open code like state, at most MaxUpdateErrorLen
//     bytes). The host updater (zeroaggro-updater) also sets component
//     (optional open code like state: the service it updates, "cloud" or
//     "relay"; omitted for the agent's own self-update) and current_version
//     (optional, like available_version: that service's running version);
//     its own version is agent_version. collectors (optional array, at most
//     MaxCollectorKinds, unique by kind): sent only by a relay that reports
//     to a cloud like an agent (issue #150, ADR 0017), counts of its
//     collectors for display only: kind (required, open code like
//     update.state, at most MaxCollectorKindLen bytes, e.g. "imap"), total
//     (1..MaxCollectorCount), ok and failing (ok + failing <= total). It
//     never carries a collector's ID, name, host, account or error text.
//   - snapshots (array, optional): at most one per source_id, at most
//     MaxSnapshotsPerBatch. Each is the COMPLETE current set of issues of
//     that source: issues missing from it resolve, and "issues": [] means
//     all clear. "issues" must be an array; null or missing is rejected. A
//     source without a snapshot in the batch is left unchanged, which is
//     what an agent must do when a collector fails (or report a
//     collector-failure observation instead). Never send an empty snapshot
//     for a failed collector.
//   - snapshots[].issues[] (Observation): stable_key (required, 1..256 bytes
//     of UTF-8 without control characters, colons allowed), severity
//     (required, "info" | "warn" | "critical"), title (required, non-blank,
//     at most MaxTitleLen runes, no control characters), detail (optional, at
//     most MaxDetailLen runes), url (optional, absolute http/https URL with a
//     host; other schemes such as javascript: are rejected because the URL is
//     rendered as a link), route_tags (optional, at most MaxRouteTags unique
//     tags of [a-z0-9_-], each at most MaxRouteTagLen bytes). stable_key is
//     unique within a snapshot.
//   - metrics[] (MetricSample, optional, at most MaxMetricsPerBatch): time
//     (RFC3339 UTC, required), source_id, metric_name ([a-z0-9_.], starts
//     with a letter, unit in the suffix: _percent, _bytes, _seconds, _count),
//     value (finite float). Receivers deduplicate on
//     (source_id, metric_name, time). A sample dated more than MaxClockSkew
//     after the receiver's clock (FutureDated) is not a validation error:
//     the receiver drops that sample (DropFutureMetrics) and accepts the
//     rest of the batch.
//
// ProjectID and SourceID are 1..128 bytes of [A-Za-z0-9_./-] (no colon),
// made of "/"-separated segments that are never empty, "." or "..": no
// leading or trailing "/", no "a//b", no "x/../prod". Receivers route by ID
// in URL paths, where such IDs would be cleaned into a different ID.
// Agents must sanitize configured names into this form. An AgentID (used by
// receivers as a /nodes/{agent_id} path segment and in the Dead-Man's-Switch
// source ID) is exactly one such segment. This is a v1 tightening made
// before any agent shipped.
//
// The encoded batch is at most MaxBatchBytes; DecodeBatch rejects larger
// input with ErrBatchTooLarge (HTTP 413). One snapshot at every limit always
// fits; an agent splits snapshots and metrics across batches when needed.
//
// # Trust boundary
//
// Agents MUST NOT send project_id. The receiver derives the project from the
// ingest token, which is scoped to exactly one project; a project_id field in
// the JSON is ignored like any other unknown field.
//
// Receivers MUST also authorize every source_id in a batch (snapshots and
// metrics alike) against the authenticated agent, before writing anything.
// An agent may write only sources bound to it, plus unknown non-reserved IDs,
// which it claims on first use: a source_id unknown in the receiver's scope
// (cloud: the project; relay: the relay instance) is created and bound to the
// agent that first sends it, whether it appears in a snapshot or only in
// metrics. A batch is rejected as a whole (HTTP 403, nothing claimed or
// written) if it names:
//
//   - a source bound to a different agent: there is no takeover, because an
//     empty snapshot for a foreign source would resolve its issues and
//     delete their sink messages;
//   - a reserved, receiver-owned ID (IsReservedSourceID: prefix
//     ReservedSourcePrefix, "zeroaggro/", case-insensitive), e.g. the
//     Dead-Man's-Switch source "zeroaggro/dms/<agent_id>" built by
//     DeadMansSwitchSourceID;
//   - new sources that would raise the agent's bound sources above
//     MaxAutoSourcesPerAgent (existing bound sources, disabled ones included,
//     plus the new IDs in the batch). The error body says the cap was hit.
//
// A batch naming the agent's own disabled source is accepted, and that
// source's snapshot and metrics are dropped; disabling a source resolves its
// open issues at once.
//
// The Dead-Man's-Switch is receiver-side: a receiver opens it when
// now - last heartbeat >= DeadMansSwitchMissedHeartbeats send intervals, by
// reconciling DeadMansSwitchObservation (stable key "heartbeat", critical)
// into DeadMansSwitchSourceID(agent), and resolves it with an empty snapshot
// once a heartbeat arrives. The observation never changes during one
// outage, so it opens once and is never updated.
//
// # Clocks
//
// All timestamps are RFC3339 in UTC. Receivers stamp first_seen_at,
// last_seen_at and resolved_at with their own clock. The agent's sent_at and
// observed_at are informational only, because agent clocks may be skewed.
// Metric sample times are the only agent timestamps receivers store; they
// drop future-dated ones (see metrics[] above and ADR 0001 §8).
//
// # Stored and API model: Issue
//
//	{
//	  "id": "proj_01:src_github:github:HomeWarden#pr-4",
//	  "project_id": "proj_01",
//	  "source_id": "src_github",
//	  "stable_key": "github:HomeWarden#pr-4",
//	  "severity": "warn",
//	  "title": "HomeWarden #4: bump vite",
//	  "detail": "Opened by dependabot 2d ago",
//	  "url": "https://github.com/example/HomeWarden/pull/4",
//	  "route_tags": ["ops"],
//	  "status": "open",
//	  "first_seen_at": "2026-12-11T10:00:00Z",
//	  "last_seen_at": "2026-12-11T14:00:00Z",
//	  "resolved_at": null
//	}
//
// id is "project_id:source_id:stable_key" (see IssueKey); it is unambiguous
// because project and source IDs contain no colon. id names the issue, not
// one occurrence of it: a stable key that resolves and later reappears keeps
// its id. One occurrence is identified by (id, first_seen_at). At most one
// occurrence per id is open at a time, and resolved occurrences are kept as
// history, never overwritten by a reopen. Lists that mix open and resolved
// issues (e.g. the dashboard history) must key rows by id + first_seen_at. detail and url are always
// present ("" when unset). route_tags is always an array, sorted and unique.
// status is "open" | "resolved". resolved_at is null exactly while open. A
// stable key that reappears after resolving starts a new occurrence with a
// fresh first_seen_at.
//
// # Compatibility rule
//
// version is required and must lie in [MinSupportedVersion, Version] (both 1
// today); anything else is rejected with an error matching
// ErrUnsupportedVersion. Within v1 only additive, optional fields are
// allowed, and decoders ignore unknown JSON fields (forward compatibility).
// Adding an enum value (severity, status, active endpoint, update mode,
// update channel) or any rename, removal or semantic change is breaking: it
// bumps Version, and receivers accept N and N-1 during the migration.
//
// Deliberate exception: heartbeat.update.state, heartbeat.update.last_error,
// heartbeat.failover_reason and heartbeat.collectors[].kind are open codes,
// not enums. Validation checks only their charset, so a later agent may
// report a new state, error code, failover reason or collector kind within
// v1; receivers must accept unknown codes, display update codes and
// collector kinds verbatim and treat an unknown failover reason as an ordinary
// failover.
//
// # Validation
//
// DecodeBatch decodes and validates in one step. Every error caused by the
// input matches ErrInvalid via errors.Is (a failure of the reader itself does
// not), and a *ValidationError names the offending field
// path, e.g. "protocol: snapshots[0].issues[2].stable_key: must not be empty".
package protocol
