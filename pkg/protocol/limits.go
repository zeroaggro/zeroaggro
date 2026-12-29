package protocol

// Wire limits. Values beyond them are rejected by validation. Raising a limit
// is backwards compatible for senders but not for older receivers, so a raise
// must ship to receivers before agents rely on it.
const (
	// MaxIDLen is the maximum length of a ProjectID or SourceID in bytes.
	MaxIDLen = 128
	// MaxStableKeyLen is the maximum length of a StableKey in bytes.
	MaxStableKeyLen = 256
	// MaxTitleLen is the maximum length of an issue title in runes.
	MaxTitleLen = 200
	// MaxDetailLen is the maximum length of an issue detail in runes.
	MaxDetailLen = 2000
	// MaxURLLen is the maximum length of an issue URL in bytes.
	MaxURLLen = 2048
	// MaxRouteTags is the maximum number of route tags on one issue.
	MaxRouteTags = 8
	// MaxRouteTagLen is the maximum length of one route tag in bytes. Route
	// tags are non-empty, use the charset [a-z0-9_-] and are unique per issue.
	MaxRouteTagLen = 32
	// MaxBatchBytes is the maximum encoded size of one Batch. DecodeBatch
	// enforces it and returns ErrBatchTooLarge beyond it, so every receiver
	// applies the same limit.
	//
	// The per-field and per-snapshot limits are sized so that one snapshot at
	// every limit fits, even with JSON escaping at its worst (tested): a
	// snapshot can always be sent. A full batch at every limit does not fit,
	// so an agent splits snapshots and metrics across several batches when
	// the encoded size would exceed MaxBatchBytes.
	MaxBatchBytes = 32 << 20
	// MaxSnapshotsPerBatch is the maximum number of snapshots in one Batch.
	MaxSnapshotsPerBatch = 64
	// MaxObservationsPerSnapshot is the maximum number of observations in one
	// Snapshot.
	MaxObservationsPerSnapshot = 500
	// MaxMetricsPerBatch is the maximum number of metric samples in one Batch.
	MaxMetricsPerBatch = 5000
	// MaxMetricNameLen is the maximum length of a metric name in bytes.
	MaxMetricNameLen = 128
	// MaxHeartbeatFieldLen is the maximum length in bytes of each Heartbeat
	// string field (agent_version, hostname, os, arch).
	MaxHeartbeatFieldLen = 255
	// MaxIntervalSec is the maximum Heartbeat.IntervalSec (one day).
	MaxIntervalSec = 86400
	// MaxCollectorKinds is the maximum number of Heartbeat.Collectors
	// entries (one per collector kind).
	MaxCollectorKinds = 16
	// MaxCollectorKindLen is the maximum length of a CollectorKind in bytes.
	MaxCollectorKindLen = 32
	// MaxCollectorCount is the maximum CollectorHealth.Total.
	MaxCollectorCount = 1000
	// MaxUpdateCodeLen is the maximum length of UpdateStatus.State in bytes.
	MaxUpdateCodeLen = 32
	// MaxUpdateErrorLen is the maximum length of UpdateStatus.LastError in
	// bytes.
	MaxUpdateErrorLen = 64
	// MaxUpdateVersionLen is the maximum length in bytes of
	// UpdateStatus.AvailableVersion and RolledBackFrom.
	MaxUpdateVersionLen = 64
)
