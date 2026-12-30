/**
 * View models: what views and domain helpers consume.
 *
 * The http adapter builds them from the wire DTOs in ./wire.ts (docs/adr/0003-read-api.md) via
 * ./map.ts; the fixture adapter serves the approved mockup's richer demo data in the same shape.
 * A field the read API does not provide is `null` in http mode, and views HIDE that detail
 * instead of inventing it. Issue fields keep protocol.Issue's snake_case names.
 */

export type Severity = 'info' | 'warn' | 'critical';
export type IssueStatus = 'open' | 'resolved';
export type ProjectRole = 'owner' | 'editor' | 'viewer';

/** RFC3339 timestamp, e.g. "2026-12-11T14:00:00Z" (the API may send up to 9 fractional digits). */
export type IsoTime = string;

/** Optional, fixture-only display detail; the read API never sends it. */
export interface IssueUiMeta {
  /** Human label for where the issue came from, e.g. "nas-01 · disk". */
  source_label?: string;
  /** Telegram channel currently holding the message, e.g. "#ops-alerts". */
  sink_channel?: string;
  /** True when the sink notified loudly (critical). */
  loud?: boolean;
  /** Age of the current Telegram message in hours (rotates at 44h). */
  message_age_hours?: number;
  /** Number of silent 44h rotations so far. */
  rotations?: number;
  /** Number of updates since the issue opened. */
  update_count?: number;
  /** Drilldown target when the issue's source is not bound to a node. */
  node_id?: string;
  /** Label for the primary action link (the link itself is `Issue.url`). */
  link_label?: string;
  /** Short note shown in the resolved history, e.g. "merged". */
  resolution_note?: string;
}

/** Canonical standing issue (protocol.Issue). */
export interface Issue {
  /**
   * `${project_id}:${source_id}:${stable_key}`. Stable across resolve and reopen, so lists that
   * mix open and resolved occurrences key rows by `id` plus `first_seen_at` (see occurrenceKey).
   */
  id: string;
  project_id: string;
  source_id: string;
  stable_key: string;
  /** May hold an unknown string from a newer server; domain/severity normalizes it. */
  severity: Severity;
  title: string;
  /** Free text; always present, "" when unset. */
  detail: string;
  /** http(s) link; always present, "" when unset. Pass through safeHttpUrl() before use. */
  url: string;
  /** Sorted and unique; always an array. */
  route_tags: string[];
  status: IssueStatus;
  /** When this occurrence started; a reopen after resolve starts a new occurrence. */
  first_seen_at: IsoTime;
  last_seen_at: IsoTime;
  /** Null exactly while status is "open". */
  resolved_at: IsoTime | null;
  ui_meta?: IssueUiMeta;
}

export interface ProjectMember {
  user_id: string;
  name: string;
  role: ProjectRole;
  /** True for the member that is the calling user. */
  is_you: boolean;
}

export type ProjectIcon = 'home' | 'gamepad' | 'server';

export interface Project {
  id: string;
  name: string;
  /** The calling user's role in this project. */
  role: ProjectRole;
  /** null: the read API does not list members (yet). */
  members: ProjectMember[] | null;
  /** null: unknown (not in the read API). */
  node_count: number | null;
  /** null: unknown (not in the read API). */
  source_count: number | null;
  /** Saved local relay URL attached to this project; null when none or unknown. */
  relay_url: string | null;
  /** The metric ranges the project's plan and server allow, shortest first. */
  metric_ranges: readonly MetricRange[];
  ui_meta?: { icon?: ProjectIcon };
}

/* ───────── Team (cloud members and invitations, ADR 0005 "Invitations") ───────── */

/** A member of a cloud project. The API knows members by email; there are no display names. */
export interface TeamMember {
  user_id: string;
  email: string;
  role: ProjectRole;
  joined_at: IsoTime;
}

/** An invitation of a project, as its owners see it. */
export interface PendingInvitation {
  id: string;
  email: string;
  role: ProjectRole;
  /** The inviting user's ID; null once that account is gone. */
  invited_by: string | null;
  created_at: IsoTime;
  expires_at: IsoTime;
}

/** An invitation addressed to the signed-in user. */
export interface ReceivedInvitation {
  id: string;
  project: { id: string; name: string };
  role: ProjectRole;
  /** null once the inviter's account is gone. */
  invited_by_email: string | null;
  expires_at: IsoTime;
}

/**
 * What an invite link may sign up as (#244): `operator` (an invitation to the cloud itself) or
 * `project` (an invitation to a project, accepted on the dashboard after signing in).
 */
export type InviteKind = 'operator' | 'project';

/** A live invite token, as its holder sees it (POST /api/v1/auth/invite/inspect). */
export interface InviteInfo {
  /** The invited address: the only one this link signs up. */
  email: string;
  kind: InviteKind;
  /** The address already has a verified account: its owner signs in instead. */
  existingAccount: boolean;
}

/* ───────── Account (cloud GET /api/v1/me) ───────── */

/** The signed-in cloud user. */
export interface AccountUser {
  id: string;
  email: string;
  created_at: IsoTime;
  email_verified: boolean;
  /** False for a passkey-only account (ADR 0016). */
  has_password: boolean;
}

/** One of the user's projects with the user's role in it. */
export interface AccountMembership {
  project: { id: string; name: string; plan_tier: string; created_at: IsoTime };
  role: ProjectRole;
}

export interface Account {
  user: AccountUser;
  memberships: AccountMembership[];
  /** How many passkeys the account has (ADR 0016); 0 on a server without passkeys. */
  passkey_count: number;
  /** The account's plan tier (#249). Absent from an older server, like the two counts below. */
  account_tier?: string;
  /** Projects the account owns (its plan pays for them), of `max_owned_projects`. */
  owned_projects?: number;
  max_owned_projects?: number;
}

/* ───────── Project lifecycle (cloud, #249) ───────── */

/** What a project's plan allows. */
export interface ProjectLimits {
  max_agents: number;
  /** Counts the owner and the pending invitations. */
  max_members: number;
  max_analytics_apps: number;
  /** Per analytics app and UTC day. */
  analytics_daily_events: number;
  analytics_retention_days: number;
  analytics_rollup_retention_days: number;
}

/** One project with the caller's role and its plan's limits. */
export interface ProjectDetails extends AccountMembership {
  /** The caller's account pays for the project: its plan sets the limits. */
  billing_owner: boolean;
  limits: ProjectLimits;
}

/** What deleting a project would do now. */
export interface ProjectDeletionPreview {
  project: { id: string; name: string };
  /** Emails of the members who would lose the project. */
  other_members: string[];
  pending_invitations: number;
  agents: number;
  sources: number;
  sinks: number;
  analytics_apps: number;
}

/* ───────── Passkeys (cloud GET /api/v1/account/passkeys, ADR 0016) ───────── */

/** Where a passkey lives: a security key, or a device or password manager (`device`, the default). */
export type PasskeyIcon = 'device' | 'key';

/** One enrolled passkey of the signed-in account. Never key material. */
export interface Passkey {
  id: string;
  label: string;
  icon: PasskeyIcon;
  created_at: IsoTime;
  last_used_at: IsoTime | null;
  /** Its signature counter went backwards once: it may have been copied. */
  clone_warning: boolean;
  /** This browser's session signed in with it. */
  current: boolean;
}

/* ───────── Account deletion (cloud GET /api/v1/me/deletion, DELETE /api/v1/me) ───────── */

/** A project the user owns alone: deleted with the account. */
export interface DeletedProject {
  id: string;
  name: string;
}

/** A project the user owns that another owner keeps. */
export interface TransferredProject {
  id: string;
  name: string;
  /** Who becomes its billing owner; null when the server does not show it. */
  new_owner_email: string | null;
}

/** A project the user owns with other members but no other owner: it blocks the deletion. */
export interface SharedProject {
  id: string;
  name: string;
  /** The other members' emails, in join order. */
  other_members: string[];
}

/** A membership in someone else's project: it ends, the project stays. */
export interface LeftMembership {
  project_id: string;
  project_name: string;
  role: ProjectRole;
  /** Set when the user is the only owner: this billing owner is made owner again. */
  owner_email: string | null;
}

/** What deleting the account would do now. */
export interface AccountDeletionPreview {
  deleted_projects: DeletedProject[];
  transferred_projects: TransferredProject[];
  shared_projects: SharedProject[];
  left_memberships: LeftMembership[];
}

/** The account export as a download: the JSON file and the name the server gave it, if any. */
export interface AccountExportFile {
  blob: Blob;
  /** The Content-Disposition filename, when it is a safe plain name; else null. */
  filename: string | null;
}

export type SourceType = 'agent' | 'github' | 'heartbeat' | 'imap' | 'http' | 'home_assistant' | 'ping';

/** Poll interval in seconds, or 'push' for push-based sources. */
export type SourceInterval = number | 'push';

export interface Source {
  id: string;
  project_id: string;
  /** Bound agent; null when the source is not bound to one. */
  agent_id: string | null;
  /** null: unknown kind (the relay does not send one; the cloud may send an unknown one). */
  type: SourceType | null;
  name: string;
  /** null: no description available. */
  description: string | null;
  /** Where the collector runs, e.g. "agent on nas-01"; null when unknown. */
  runs_on: string | null;
  /** null: unknown. */
  interval: SourceInterval | null;
  route_tags: string[];
  enabled: boolean;
  /** Created by the receiver itself (Dead-Man's-Switch, relay-local collector sources), never claimed over ingest. */
  receiver_owned: boolean;
  /** Cloud only: claimed automatically on first ingest; null when unknown. */
  auto_claimed: boolean | null;
  created_at: IsoTime | null;
  /** Runs inside zeroaggro-relay; credentials never reach Cloud. null: locality unknown. */
  local_only: boolean | null;
  /** Reads only allowlisted 127.0.0.1 URLs from the agent's local config. */
  loopback_allowlist: boolean;
}

export type MetricRange = '1h' | '6h' | '24h' | '7d' | '30d' | '90d' | '365d';
/** Every range the dashboard knows, shortest first. A project offers only its `metric_ranges`. */
export const METRIC_RANGES: readonly MetricRange[] = ['1h', '6h', '24h', '7d', '30d', '90d', '365d'];
/** What every receiver answers: the relay, and a cloud from before the longer ranges. */
export const BASE_METRIC_RANGES: readonly MetricRange[] = ['1h', '6h', '24h'];

/** What a time series is made of: raw samples or rollup buckets, finest first. */
export const RESOLUTIONS = ['raw', '5m', '1h', '1d'] as const;
export type Resolution = (typeof RESOLUTIONS)[number];
export type RollupTier = Exclude<Resolution, 'raw'>;

/**
 * The time selection of a series request: a named range up to now, or the window [from, to) in
 * epoch milliseconds, never both. The server picks the resolution by the length; `minTier` is the
 * finest one wanted, so charts that share a time axis get the same buckets.
 */
export type SeriesWindow = ({ range: MetricRange; from?: undefined; to?: undefined } | { range?: undefined; from: number; to: number }) & {
  minTier?: RollupTier;
};

export interface NodeDisk {
  /** Stable identity within the node (source and full disk slug); never shown. */
  key: string;
  /** Display name of the mount. */
  mount: string;
  used_bytes: number;
  total_bytes: number;
  /** Warn threshold in percent, when one is configured. */
  warn_pct: number | null;
  /** Forecast days until full, when known. */
  full_in_days: number | null;
}

export interface NodeFolder {
  path: string;
  size_bytes: number;
  /** null: no 7-day history available. */
  delta_7d_bytes: number | null;
}

export type BeatState = 'ok' | 'late' | 'miss';

export interface NodeHeartbeat {
  name: string;
  /** Human-readable rule, e.g. "every 30s · critical after 3 missed". */
  rule: string;
  /** Current state; null before the first beat. */
  state: BeatState | null;
  last_seen_at: IsoTime | null;
  next_due_at: IsoTime | null;
  /** Oldest first; null when no beat history is available. */
  history: BeatState[] | null;
}

/**
 * protocol.UpdateStatus of a node (#115), with every omitted field as "" / false / null. Mode,
 * channel and state pass unknown values through verbatim; views fall back for what they do not know.
 */
export interface NodeUpdate {
  /** What the status is about when it is not the agent itself: a host updater's service ("cloud", "relay"); "" for the agent. */
  component: string;
  /** The running version of `component`; "" for the agent's own status or when unknown. */
  current_version: string;
  mode: string;
  /** "stable" | "edge", or "" when not reported. */
  channel: string;
  state: string;
  available_version: string;
  security_forced: boolean;
  last_check_at: IsoTime | null;
  last_error: string;
  rolled_back_from: string;
}

/** api.NodeStatus (ADR 0003 node status table). */
export type NodeStatus = 'ok' | 'late' | 'missing' | 'never_seen';

/** Newest sample of one (source, metric) of a node (api.LatestMetric). */
export interface LatestMetric {
  source_id: string;
  metric_name: string;
  time: IsoTime;
  value: number;
}

/** What a device is: a host agent, or a home relay reporting its own heartbeat (#150). */
export type DeviceRole = 'agent' | 'relay';

/** How many collectors of one kind a relay runs. `kind` is an open code (`imap`, `homeassistant`, …). */
export interface CollectorSummary {
  kind: string;
  total: number;
  ok: number;
  failing: number;
}

/** A device as the cloud manages it (store.Agent). Its reports are the Node with the same ID. */
export interface Agent {
  id: string;
  name: string;
  kind: DeviceRole;
  status: 'pending' | 'online' | 'offline';
  last_seen_at: IsoTime | null;
}
export interface NewAgentInput {
  name: string;
  kind: DeviceRole;
  add_starter_card?: boolean;
}
/** The answer of a create: `token` is shown this once and never readable again. */
export interface AgentWithToken {
  agent: Agent;
  token: string;
}

export interface Node {
  id: string;
  project_id: string;
  name: string;
  role: DeviceRole;
  /** What the node is, e.g. "Linux amd64"; "" when the node never reported. The version is in agent_version. */
  kind: string;
  /** The version the agent runs (a host updater's own version); "" when the node never reported. */
  agent_version: string;
  /** The self-update status of its last accepted heartbeat (#115); null when it reported none. */
  update: NodeUpdate | null;
  status: NodeStatus;
  /** Seconds between two heartbeats; null before the first one. */
  interval_sec: number | null;
  last_seen_at: IsoTime | null;
  next_due_at: IsoTime | null;
  default_range: MetricRange;
  /** Short headline numbers, e.g. "CPU 9% · RAM 61%"; null when nothing is known. */
  summary: string | null;
  /** Last 4 characters of the agent ingest token, for display; null when unknown. */
  token_hint: string | null;
  /** Open issues of the node's sources; null when unknown. */
  open_issues: number | null;
  worst_severity: Severity | null;
  /** Source IDs bound to this node (issues of these sources belong to it). */
  sources: string[];
  /** A relay's collector counts per kind; [] for an agent, or when the relay reported none. */
  collectors: CollectorSummary[];
  latest: LatestMetric[];
  disks: NodeDisk[];
  folders: NodeFolder[];
  heartbeats: NodeHeartbeat[];
}

export type MetricGroup = 'system' | 'custom';
export type MetricFormat = 'percent' | 'bytes' | 'seconds' | 'count' | 'number';

export interface MetricThreshold {
  at: number;
  direction: 'below' | 'above';
  label: string;
}

export interface MetricSeries {
  /** Unique key of the series within its response. */
  metric: string;
  /** What the API calls it: a metric of one of the device's sources. */
  source_id: string;
  metric_name: string;
  name: string;
  group: MetricGroup;
  source_label: string;
  /** Extra display unit after the value ("TPS", "/ 100 slots"); "" when the format says it all. */
  unit: string;
  format: MetricFormat;
  /** False: the chart's axis may start above zero, because the changes are small (a tick rate). */
  from_zero: boolean;
  threshold: MetricThreshold | null;
  /** One value per bucket, oldest first; null = no samples (the chart breaks the line). */
  values: (number | null)[];
}

export interface NodeMetrics {
  node_id: string;
  /** Null for an explicit window. */
  range: MetricRange | null;
  /** Null from a server older than the zoomable charts. */
  resolution: Resolution | null;
  start_at: IsoTime;
  /** Width of a bucket; a multiple of the resolution's. */
  step_sec: number;
  series: MetricSeries[];
}

/* ───────── Sinks (ADR 0011; ApiContext.capabilities.sinks and relaySinks gate them) ───────── */

/** api.SinkErrorKind: the outcome of a sink call. A status never stores `ok` as an error. */
export const SINK_ERROR_KINDS = [
  'ok',
  'blocked_address',
  'unreachable',
  'timeout',
  'tls_error',
  'auth_failed',
  'not_found',
  'rate_limited',
  'rejected',
  'server_error',
  'invalid_config',
] as const;
export type SinkErrorKind = (typeof SINK_ERROR_KINDS)[number];
/** A kind this build doesn't know (a newer server): shown with a generic text. */
export type SinkOutcome = SinkErrorKind | 'unknown';

/** api.SinkStatus. null = not set. */
export interface SinkStatus {
  last_delivered_at: IsoTime | null;
  last_error: { at: IsoTime; kind: SinkOutcome } | null;
  /** Held after the target asked to slow down (429); tests are refused until then. */
  held_until: IsoTime | null;
}

export type SmtpTls = 'starttls' | 'tls';
export type EmailTransport = 'cloud' | 'smtp';

export interface TelegramSinkInfo {
  /** The chat; part of the sink ID, so it never changes. */
  chat_id: number;
  /** Redacted: "••••" + last 4, or "" when the stored config did not open. */
  bot_token: string;
}

export interface WebhookSinkInfo {
  url: string;
  /** Redacted; the full secret is shown once, on create and rotate. */
  secret: string;
}

export interface SmtpSinkInfo {
  host: string;
  port: number;
  tls: string;
  username: string;
  /** True when a password is stored (the API never shows any part of it). */
  password_set: boolean;
  from: string;
}

export interface EmailSinkInfo {
  transport: string;
  /** User IDs mailed (transport cloud). */
  members: string[];
  /** Addresses mailed (transport smtp). */
  to: string[];
  smtp: SmtpSinkInfo | null;
}

/** A push sink's priority per severity (each service has its own scale). */
export interface SinkPriorities {
  info: number;
  warn: number;
  critical: number;
}

export interface NtfySinkInfo {
  server_url: string;
  topic: string;
  /** Redacted ("••••" + last 4), or "" when no access token is stored. */
  token: string;
  priorities: SinkPriorities;
}

export interface GotifySinkInfo {
  server_url: string;
  /** Redacted, or "" when none is stored. */
  app_token: string;
  priorities: SinkPriorities;
}

/** Pushover emergency priority (2) for critical issues: retry and expire in seconds. */
export interface PushoverEmergency {
  retry_sec: number;
  expire_sec: number;
}

export interface PushoverSinkInfo {
  /** Redacted, or "" when none is stored. */
  user_key: string;
  /** Redacted, or "" when none is stored. */
  api_token: string;
  /** "" = all devices. */
  device: string;
  priorities: SinkPriorities;
  /** null = off. */
  emergency: PushoverEmergency | null;
}

/** Fixture-only display detail of a Telegram sink; the API never sends it. */
export interface SinkUiMeta {
  /** e.g. "Home Ops · 1 member". */
  group_label?: string;
}

/** What only a relay's sink has. */
export interface RelaySinkInfo {
  /** The default Telegram chat: besides its tags it gets every issue no Telegram route matches. */
  fallback: boolean;
}

/**
 * A cloud sink (store.Sink): exactly the block of `type` is non-null for a known type. Or, with
 * `relay` set, a sink of the relay's config file (api.RelaySink): read-only, and every block is
 * null because the relay names no targets.
 */
export interface Sink {
  /** "<type>:<id>", e.g. "telegram:-1001234" or "webhook:<26 chars>". */
  id: string;
  project_id: string;
  type: string;
  /** May be "" (optional display name). */
  name: string;
  /** Sorted; empty = receives every issue (public/pkg/sink Route.Receives). */
  route_tags: string[];
  enabled: boolean;
  min_severity: Severity;
  /** null for a relay sink. */
  created_at: IsoTime | null;
  relay?: RelaySinkInfo;
  telegram: TelegramSinkInfo | null;
  webhook: WebhookSinkInfo | null;
  email: EmailSinkInfo | null;
  ntfy: NtfySinkInfo | null;
  gotify: GotifySinkInfo | null;
  pushover: PushoverSinkInfo | null;
  status: SinkStatus;
  ui_meta?: SinkUiMeta;
}

/** A sink as create and rotate-secret return it: `secret` is the webhook secret, shown this once. */
export interface SinkWithSecret {
  sink: Sink;
  secret: string | null;
}

/** POST .../sinks/{id}/test. */
export interface SinkTestResult {
  result: SinkOutcome;
  at: IsoTime;
  held_until: IsoTime | null;
}

export interface SmtpInput {
  host: string;
  port: number;
  tls: SmtpTls;
  username?: string;
  password?: string;
  from: string;
}

export interface EmailInput {
  transport: EmailTransport;
  members?: string[];
  to?: string[];
  smtp?: SmtpInput;
}

export interface NtfyInput {
  server_url: string;
  topic: string;
  token?: string;
  priorities: SinkPriorities;
}

export interface GotifyInput {
  server_url: string;
  app_token: string;
  priorities: SinkPriorities;
}

export interface PushoverInput {
  user_key: string;
  api_token: string;
  device: string;
  priorities: SinkPriorities;
  /** Omitted = off. */
  emergency?: PushoverEmergency;
}

/** The POST .../sinks body (cloud sinkInput). min_severity is always explicit. */
export interface NewSinkInput {
  type: string;
  name: string;
  route_tags: string[];
  enabled?: boolean;
  min_severity: Severity;
  telegram?: { bot_token: string; chat_id: number };
  webhook?: { url: string };
  email?: EmailInput;
  ntfy?: NtfyInput;
  gotify?: GotifyInput;
  pushover?: PushoverInput;
}

/** The PATCH body (cloud sinkUpdateInput): omitted fields stay, an omitted secret is kept. */
export interface SinkPatch {
  name?: string;
  route_tags?: string[];
  enabled?: boolean;
  min_severity?: Severity;
  telegram?: { bot_token: string };
  webhook?: { url: string };
  email?: {
    transport?: EmailTransport;
    members?: string[];
    to?: string[];
    smtp?: Partial<SmtpInput>;
  };
  /** A token that is omitted or empty is kept; clear_token removes it. */
  ntfy?: Partial<NtfyInput> & { clear_token?: true };
  gotify?: Partial<GotifyInput>;
  /** emergency: null turns it off. */
  pushover?: Partial<Omit<PushoverInput, 'emergency'>> & { emergency?: PushoverEmergency | null };
}

export type ConnectionMode = 'cloud' | 'cloud_offline' | 'relay';

export interface ConnectionStatus {
  mode: ConnectionMode;
  /** Cloud region label, e.g. "Falkenstein". */
  region: string | null;
  /** Local relay URL the dashboard can switch to (or is served by), if known. */
  relay_url: string | null;
  /** When the data on screen was last synced (offline / relay modes). */
  cached_at: IsoTime | null;
}
