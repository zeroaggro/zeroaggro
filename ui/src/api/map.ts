/**
 * Pure wire → view-model mapping for the http adapter (the only caller is ./http.ts).
 *
 * Display fields are DERIVED from what the read API sends (docs/adr/0003-read-api.md); a
 * view-model field the API has no data for becomes `null` and the views hide it. Nothing here
 * invents values.
 */
import { MISSED_HEARTBEATS } from '../domain/devices';
import { formatInterval } from '../domain/format';
import type {
  Account,
  Agent,
  AccountDeletionPreview,
  AccountMembership,
  DeviceRole,
  Issue,
  LatestMetric,
  MetricFormat,
  MetricGroup,
  MetricSeries,
  Node,
  NodeDisk,
  NodeFolder,
  NodeUpdate,
  NodeHeartbeat,
  NodeMetrics,
  Passkey,
  Project,
  ProjectDeletionPreview,
  ProjectDetails,
  PendingInvitation,
  ProjectRole,
  InviteInfo,
  ReceivedInvitation,
  Severity,
  SharedProject,
  Sink,
  SinkErrorKind,
  SinkOutcome,
  SinkStatus,
  SinkTestResult,
  SinkWithSecret,
  Source,
  SourceType,
  TeamMember,
} from './types';
import { BASE_METRIC_RANGES, METRIC_RANGES, SINK_ERROR_KINDS } from './types';
import type {
  WireRelaySink,
  WireSink,
  WireSinkStatus,
  WireSinkTestResult,
  WireAccountDeletionPreview,
  WireAgent,
  WireInvitation,
  WireIssue,
  WireMember,
  WireMembership,
  WireMeResponse,
  WireMetricSeries,
  WireMetricsResponse,
  WireNode,
  WirePasskey,
  WireProject,
  WireProjectDeletionPreview,
  WireProjectDetails,
  WireInviteInfo,
  WireReceivedInvitation,
  WireSharedProject,
  WireSource,
  WireUpdateStatus,
} from './wire';

/* ───────── Projects & issues ───────── */

const ROLES: readonly string[] = ['owner', 'editor', 'viewer'] satisfies ProjectRole[];

/** An unknown role string falls back to the least-privileged role. */
function toRole(role: string): ProjectRole {
  return ROLES.includes(role) ? (role as ProjectRole) : 'viewer';
}

export function mapProject(w: WireProject): Project {
  const allowed = w.allowed_metric_ranges;
  return {
    id: w.id, name: w.name, role: toRole(w.role), members: null, node_count: null, source_count: null, relay_url: null,
    // Not sent by the relay or an older cloud: the ranges every receiver has.
    metric_ranges: allowed ? METRIC_RANGES.filter((r) => allowed.includes(r)) : BASE_METRIC_RANGES,
  };
}

/** Cloud /me → Account. Unknown roles fall back to viewer like project roles. */
export function mapAccount(w: WireMeResponse): Account {
  return {
    user: {
      id: w.user.id,
      email: w.user.email,
      created_at: w.user.created_at,
      email_verified: w.user.email_verified,
      has_password: w.user.has_password ?? true,
    },
    memberships: w.projects.map(mapMembership),
    passkey_count: w.passkey_count ?? 0,
    account_tier: w.account_tier,
    owned_projects: w.owned_projects,
    max_owned_projects: w.max_owned_projects,
  };
}

export function mapMembership(m: WireMembership): AccountMembership {
  return {
    project: { id: m.project.id, name: m.project.name, plan_tier: m.project.plan_tier, created_at: m.project.created_at },
    role: toRole(m.role),
  };
}

export function mapProjectDetails(w: WireProjectDetails): ProjectDetails {
  const l = w.limits;
  return {
    ...mapMembership(w),
    billing_owner: w.billing_owner,
    limits: {
      max_agents: l.max_agents,
      max_members: l.max_members,
      max_analytics_apps: l.max_analytics_apps,
      analytics_daily_events: l.analytics_daily_events,
      analytics_retention_days: l.analytics_retention_days,
      analytics_rollup_retention_days: l.analytics_rollup_retention_days,
    },
  };
}

export function mapProjectDeletionPreview(w: WireProjectDeletionPreview): ProjectDeletionPreview {
  return {
    project: { id: w.project.id, name: w.project.name },
    other_members: [...w.other_members],
    pending_invitations: w.pending_invitations,
    agents: w.agents,
    sources: w.sources,
    sinks: w.sinks,
    analytics_apps: w.analytics_apps,
  };
}

export function mapPasskey(w: WirePasskey): Passkey {
  return {
    id: w.id,
    label: w.label,
    icon: w.icon === 'key' ? 'key' : 'device',
    created_at: w.created_at,
    last_used_at: w.last_used_at,
    clone_warning: w.clone_warning,
    current: w.current,
  };
}

/* ───────── Team ───────── */

export function mapMember(w: WireMember): TeamMember {
  return { user_id: w.user_id, email: w.email, role: toRole(w.role), joined_at: w.created_at };
}

export function mapInvitation(w: WireInvitation): PendingInvitation {
  return { id: w.id, email: w.email, role: toRole(w.role), invited_by: w.invited_by, created_at: w.created_at, expires_at: w.expires_at };
}

/** An unknown kind reads as the cloud invitation: its texts promise nothing about a project. */
export function mapInviteInfo(w: WireInviteInfo): InviteInfo {
  return { email: w.email, kind: w.kind === 'project' ? 'project' : 'operator', existingAccount: w.existing_account };
}

export function mapReceivedInvitation(w: WireReceivedInvitation): ReceivedInvitation {
  return {
    id: w.id,
    project: { id: w.project.id, name: w.project.name },
    role: toRole(w.role),
    invited_by_email: w.invited_by_email,
    expires_at: w.expires_at,
  };
}

export function mapSharedProject(w: WireSharedProject): SharedProject {
  return { id: w.id, name: w.name, other_members: [...w.other_members] };
}

/** GET /api/v1/me/deletion → AccountDeletionPreview. An omitted email is null. */
export function mapDeletionPreview(w: WireAccountDeletionPreview): AccountDeletionPreview {
  return {
    deleted_projects: w.deleted_projects.map((p) => ({ id: p.id, name: p.name })),
    transferred_projects: w.transferred_projects.map((p) => ({ id: p.id, name: p.name, new_owner_email: p.new_owner_email || null })),
    shared_projects: w.shared_projects.map(mapSharedProject),
    left_memberships: w.left_memberships.map((m) => ({
      project_id: m.project_id,
      project_name: m.project_name,
      role: toRole(m.role),
      owner_email: m.owner_email || null,
    })),
  };
}

/**
 * Severity passes through unchanged even when unknown: domain/severity.normalizeSeverity maps it
 * at every lookup, so a newer server's severity never crashes a view.
 */
export function mapIssue(w: WireIssue): Issue {
  return {
    id: w.id,
    project_id: w.project_id,
    source_id: w.source_id,
    stable_key: w.stable_key,
    severity: w.severity as Severity,
    title: w.title,
    detail: w.detail,
    url: w.url,
    route_tags: [...w.route_tags],
    status: w.status,
    first_seen_at: w.first_seen_at,
    last_seen_at: w.last_seen_at,
    resolved_at: w.resolved_at,
  };
}

/* ───────── Metrics ───────── */

/** Prefixes of the agent's built-in collectors (public/internal/agent/collector). */
const SYSTEM_PREFIXES = ['cpu_', 'memory_', 'disk_', 'folder_', 'load_', 'swap_', 'net_'] as const;

export function metricGroup(metricName: string): MetricGroup {
  return SYSTEM_PREFIXES.some((p) => metricName.startsWith(p)) ? 'system' : 'custom';
}

/** api.MetricUnit → display format; "" (no unit suffix) is a plain number. */
export function metricFormat(unit: string): MetricFormat {
  return unit === 'percent' || unit === 'bytes' || unit === 'seconds' || unit === 'count' ? unit : 'number';
}

const capitalize = (s: string) => (s ? s.charAt(0).toUpperCase() + s.slice(1) : s);
const words = (s: string) => s.replace(/_+/g, ' ').trim();

/**
 * config.DiskSlug's hash suffix: "__" + 8 lowercase hex characters of sha256(path). Slug never
 * emits "__", so only a hashed slug ends with it.
 */
const DISK_HASH_SUFFIX = /__[0-9a-f]{8}$/;

const stripDiskHash = (slug: string) => slug.replace(DISK_HASH_SUFFIX, '');

/**
 * Display name per full disk slug of one node: the slug without its hash suffix
 * ("mnt_backup_1__4cbb2ee7" → "mnt_backup_1"), except that a hashed slug keeps the suffix when its
 * stripped name is shared with another slug on the node, so no two disks get the same label. The
 * full slug stays the identity; this is for display only.
 */
export function diskLabels(slugs: Iterable<string>): Map<string, string> {
  const short = new Map([...new Set(slugs)].map((s) => [s, stripDiskHash(s)]));
  const owners = new Map<string, number>();
  for (const name of short.values()) owners.set(name, (owners.get(name) ?? 0) + 1);
  return new Map([...short].map(([s, name]) => [s, owners.get(name) === 1 ? name : s]));
}

/** The slug of an agent disk metric (`disk_<slug>_usage_percent|used_bytes|total_bytes`), or null. */
function diskSlugOf(metricName: string): string | null {
  return /^disk_(.+)_(?:usage_percent|used_bytes|total_bytes)$/.exec(metricName)?.[1] ?? null;
}

/** The agent reports cores 0 through 63, without zero padding. */
export function coreNumber(metric: string): number | null {
  const n = /^cpu_core_(0|[1-9]\d?)_usage_percent$/.exec(metric)?.[1];
  return n !== undefined && Number(n) < 64 ? Number(n) : null;
}

/**
 * Human label: "cpu_usage_percent" → "CPU", "disk_data_used_bytes" → "Disk data used", "players_online" → "Players online".
 * `diskLabel` names a disk slug; the default strips the hash without knowing the node's other disks.
 */
export function metricLabel(metricName: string, unit: string, diskLabel: (slug: string) => string = stripDiskHash): string {
  const core = coreNumber(metricName);
  if (core !== null) return `CPU core ${core}`;
  if (metricName === 'memory_used_bytes') return 'RAM (GB)';
  const base = unit && metricName.endsWith(`_${unit}`) ? metricName.slice(0, -(unit.length + 1)) : metricName;
  const known: Record<string, string> = { cpu_usage: 'CPU', memory_usage: 'RAM', memory_used: 'RAM used', memory_total: 'RAM total' };
  if (known[base]) return known[base];
  let m = /^disk_(.+)_(usage|used|total)$/.exec(base);
  if (m) return `Disk ${diskLabel(m[1]!)}${m[2] === 'usage' ? '' : ` ${m[2]}`}`;
  m = /^folder_(.+)_size$/.exec(base);
  if (m) return `Folder ${m[1]}`;
  return capitalize(words(base)) || metricName;
}

export function mapMetricSeries(w: WireMetricSeries, diskLabel?: (slug: string) => string): MetricSeries {
  const format = metricFormat(w.unit);
  return {
    metric: `${w.source_id}:${w.metric_name}`,
    source_id: w.source_id,
    metric_name: w.metric_name,
    name: metricLabel(w.metric_name, w.unit, diskLabel),
    group: metricGroup(w.metric_name),
    source_label: w.source_id,
    unit: '',
    format,
    from_zero: true,
    threshold: null,
    values: [...w.values],
  };
}

export function mapMetrics(w: WireMetricsResponse): NodeMetrics {
  const disks = diskLabels(w.series.map((s) => diskSlugOf(s.metric_name)).filter((s): s is string => s !== null));
  const diskLabel = (slug: string) => disks.get(slug) ?? stripDiskHash(slug);
  return {
    node_id: w.node_id, range: w.range || null, resolution: w.resolution ?? null, start_at: w.start_at, step_sec: w.step_sec,
    series: w.series.map((s) => mapMetricSeries(s, diskLabel)),
  };
}

/* ───────── Nodes ───────── */

const OS_LABELS: Record<string, string> = { linux: 'Linux', windows: 'Windows', darwin: 'macOS', freebsd: 'FreeBSD', openbsd: 'OpenBSD', netbsd: 'NetBSD' };

/** The platform, "Linux amd64"; "" for a node that never reported. The version badge shows the version. */
export function nodeKind(w: Pick<WireNode, 'os' | 'arch'>): string {
  return [OS_LABELS[w.os] ?? w.os, w.arch].filter(Boolean).join(' ');
}

/** protocol.UpdateStatus → NodeUpdate: an omitted field becomes "" / false / null; enum strings pass verbatim. */
export function mapUpdate(w: WireUpdateStatus): NodeUpdate {
  return {
    component: w.component ?? '',
    current_version: w.current_version ?? '',
    mode: w.mode,
    channel: w.channel ?? '',
    state: w.state,
    available_version: w.available_version ?? '',
    security_forced: w.security_forced ?? false,
    last_check_at: w.last_check_at ?? null,
    last_error: w.last_error ?? '',
    rolled_back_from: w.rolled_back_from ?? '',
  };
}

const latestValue = (latest: readonly LatestMetric[], name: string) => latest.find((m) => m.metric_name === name)?.value;

/** "CPU 9% · RAM 61%" from the newest samples; null when neither is known. */
export function nodeSummary(latest: readonly LatestMetric[]): string | null {
  const parts: string[] = [];
  const cpu = latestValue(latest, 'cpu_usage_percent');
  const ram = latestValue(latest, 'memory_usage_percent');
  if (cpu !== undefined) parts.push(`CPU ${Math.round(cpu)}%`);
  if (ram !== undefined) parts.push(`RAM ${Math.round(ram)}%`);
  return parts.length ? parts.join(' · ') : null;
}

/**
 * Disks from `disk_<slug>_used_bytes` + `disk_<slug>_total_bytes` pairs of the same source. `key` is
 * the source plus the full slug; `mount` is the display name from diskLabels.
 */
export function nodeDisks(latest: readonly LatestMetric[]): NodeDisk[] {
  const byKey = new Map<string, { slug: string; used?: number; total?: number }>();
  for (const m of latest) {
    const hit = /^disk_(.+)_(used|total)_bytes$/.exec(m.metric_name);
    if (!hit) continue;
    const key = `${m.source_id}\u0000${hit[1]}`;
    const d = byKey.get(key) ?? { slug: hit[1]! };
    if (hit[2] === 'used') d.used = m.value;
    else d.total = m.value;
    byKey.set(key, d);
  }
  const complete = [...byKey].filter(([, d]) => d.used !== undefined && d.total !== undefined);
  const labels = diskLabels(complete.map(([, d]) => d.slug));
  return complete.map(([key, d]) => ({
    key, mount: labels.get(d.slug)!, used_bytes: d.used!, total_bytes: d.total!, warn_pct: null, full_in_days: null,
  }));
}

export function nodeFolders(latest: readonly LatestMetric[]): NodeFolder[] {
  const out: NodeFolder[] = [];
  for (const m of latest) {
    const hit = /^folder_(.+)_size_bytes$/.exec(m.metric_name);
    if (hit) out.push({ path: hit[1]!, size_bytes: m.value, delta_7d_bytes: null });
  }
  return out;
}

/** The agent's own heartbeat, from the ADR node status (no per-beat history in the API). */
export function nodeHeartbeat(w: Pick<WireNode, 'status' | 'interval_sec' | 'last_seen_at' | 'next_due_at'>): NodeHeartbeat {
  const state = w.status === 'ok' ? 'ok' : w.status === 'late' ? 'late' : w.status === 'missing' ? 'miss' : null;
  const rule = w.interval_sec === null
    ? 'no heartbeat yet'
    : `every ${formatInterval(w.interval_sec)} · critical after ${MISSED_HEARTBEATS} missed`;
  return { name: 'Agent heartbeat', rule, state, last_seen_at: w.last_seen_at, next_due_at: w.next_due_at, history: null };
}

/** store.Agent → Agent. An unknown kind is an agent, as for a node; an unknown status is "pending". */
export function mapAgent(w: WireAgent): Agent {
  return {
    id: w.id,
    name: w.name || w.id,
    kind: deviceRole(w.kind),
    status: w.status === 'online' || w.status === 'offline' ? w.status : 'pending',
    last_seen_at: w.last_seen_at,
  };
}

const deviceRole = (kind: string | undefined): DeviceRole => (kind === 'relay' ? 'relay' : 'agent');

export function mapNode(w: WireNode): Node {
  const latest = w.latest.map((m) => ({ ...m }));
  return {
    id: w.id,
    project_id: w.project_id,
    name: w.name || w.id,
    role: deviceRole(w.kind),
    kind: nodeKind(w),
    agent_version: w.agent_version,
    update: w.update ? mapUpdate(w.update) : null,
    status: w.status,
    interval_sec: w.interval_sec,
    last_seen_at: w.last_seen_at,
    next_due_at: w.next_due_at,
    default_range: '1h',
    summary: nodeSummary(latest),
    token_hint: null,
    open_issues: w.open_issues,
    worst_severity: w.worst_severity === null ? null : (w.worst_severity as Severity),
    sources: [...w.sources],
    collectors: (w.collectors ?? []).map((c) => ({ ...c })),
    latest,
    disks: nodeDisks(latest),
    folders: nodeFolders(latest),
    heartbeats: [nodeHeartbeat(w)],
  };
}

/* ───────── Sources ───────── */

const SOURCE_TYPES: readonly string[] = ['agent', 'github', 'heartbeat', 'imap', 'http', 'home_assistant', 'ping'] satisfies SourceType[];

/**
 * Receiver-owned source prefixes (protocol.DeadMansSwitchSourcePrefix, protocol.VersionSourcePrefix,
 * collector.SourcePrefix / HealthSourcePrefix).
 */
const DMS_PREFIX = 'zeroaggro/dms/';
const VERSION_PREFIX = 'zeroaggro/ver/';

/** protocol.VersionSourceID: the receiver-owned source that holds an agent's version issues (ADR 0013). */
export function versionSourceId(agentId: string): string {
  return VERSION_PREFIX + agentId;
}
const COLLECTOR_PREFIX = 'zeroaggro/collector/';
const COLLECTOR_HEALTH_PREFIX = 'zeroaggro/collector-health/';

/**
 * What a receiver-owned source is, from its ID: the Dead-Man's-Switch of an agent, or one of the
 * two sources of a relay-local collector (ADR 0006). The read API sends no collector kind (IMAP,
 * Home Assistant), so the label names the collector ID only.
 */
function receiverSourceInfo(id: string): { description: string; runs_on: string } {
  const collector = (prefix: string) => (id.startsWith(prefix) ? id.slice(prefix.length) : null);
  const issues = collector(COLLECTOR_PREFIX);
  if (issues) return { description: `Collector · ${issues}`, runs_on: 'relay' };
  const health = collector(COLLECTOR_HEALTH_PREFIX);
  if (health) return { description: `Collector health · ${health}`, runs_on: 'relay' };
  if (id.startsWith(DMS_PREFIX)) return { description: 'Dead-Man’s-Switch · created by the receiver', runs_on: 'receiver' };
  if (id.startsWith(VERSION_PREFIX)) return { description: 'Version check · created by the receiver', runs_on: 'receiver' };
  return { description: 'Created by the receiver', runs_on: 'receiver' };
}

/** `projectId` is the project the list was requested for (api.Source carries no project_id). */
export function mapSource(w: WireSource, projectId: string): Source {
  const type = w.type !== undefined && SOURCE_TYPES.includes(w.type) ? (w.type as SourceType) : null;
  const owned = w.receiver_owned ? receiverSourceInfo(w.id) : null;
  return {
    id: w.id,
    project_id: projectId,
    agent_id: w.agent_id || null,
    type,
    name: w.id,
    description: owned?.description ?? null,
    runs_on: owned?.runs_on ?? (w.agent_id ? `agent on ${w.agent_id}` : null),
    interval: typeof w.interval_sec === 'number' ? w.interval_sec : null,
    route_tags: [],
    enabled: w.enabled,
    receiver_owned: w.receiver_owned,
    auto_claimed: w.auto_claimed ?? null,
    created_at: w.created_at,
    local_only: null,
    loopback_allowlist: false,
  };
}

/* ───────── Sinks ───────── */

/** A known error kind, or 'unknown' for one a newer server added. */
export function toSinkOutcome(kind: string): SinkOutcome {
  return (SINK_ERROR_KINDS as readonly string[]).includes(kind) ? (kind as SinkErrorKind) : 'unknown';
}

function mapSinkStatus(w: WireSinkStatus): SinkStatus {
  return {
    last_delivered_at: w.last_delivered_at ?? null,
    last_error: w.last_error ? { at: w.last_error.at, kind: toSinkOutcome(w.last_error.kind) } : null,
    held_until: w.held_until ?? null,
  };
}

/** store.Sink → Sink; the webhook's one-time `secret` is not part of the view model (see mapSinkWithSecret). */
export function mapSink(w: WireSink, projectId: string): Sink {
  const smtp = w.email?.smtp;
  return {
    id: w.id,
    project_id: projectId,
    type: w.type,
    name: w.name,
    route_tags: [...w.route_tags],
    enabled: w.enabled,
    // Unknown severities pass through like on issues; domain/severity normalizes at lookup.
    min_severity: w.min_severity as Severity,
    created_at: w.created_at,
    telegram: w.telegram ? { chat_id: w.telegram.chat_id, bot_token: w.telegram.bot_token } : null,
    webhook: w.webhook ? { url: w.webhook.url, secret: w.webhook.secret } : null,
    email: w.email
      ? {
          transport: w.email.transport,
          members: [...(w.email.members ?? [])],
          to: [...(w.email.to ?? [])],
          smtp: smtp
            ? { host: smtp.host, port: smtp.port, tls: smtp.tls, username: smtp.username, password_set: smtp.password !== '', from: smtp.from }
            : null,
        }
      : null,
    ntfy: w.ntfy ? { server_url: w.ntfy.server_url, topic: w.ntfy.topic, token: w.ntfy.token ?? '', priorities: { ...w.ntfy.priorities } } : null,
    gotify: w.gotify ? { server_url: w.gotify.server_url, app_token: w.gotify.app_token ?? '', priorities: { ...w.gotify.priorities } } : null,
    pushover: w.pushover
      ? {
          user_key: w.pushover.user_key ?? '',
          api_token: w.pushover.api_token ?? '',
          device: w.pushover.device ?? '',
          priorities: { ...w.pushover.priorities },
          emergency: w.pushover.emergency ? { retry_sec: w.pushover.emergency.retry_sec, expire_sec: w.pushover.emergency.expire_sec } : null,
        }
      : null,
    status: mapSinkStatus(w.status),
  };
}

/**
 * api.RelaySink → Sink. The relay's config spells one type differently from the catalog
 * (`home_assistant`). A config sink has no off switch: it is on while it is listed.
 */
export function mapRelaySink(w: WireRelaySink, projectId: string): Sink {
  return {
    id: w.id,
    project_id: projectId,
    type: w.type === 'home_assistant' ? 'homeassistant' : w.type,
    name: w.name,
    route_tags: [...w.route_tags],
    enabled: true,
    min_severity: w.min_severity as Severity,
    created_at: null,
    relay: { fallback: w.fallback === true },
    telegram: null,
    webhook: null,
    email: null,
    ntfy: null,
    gotify: null,
    pushover: null,
    status: mapSinkStatus(w.status),
  };
}

export function mapSinkWithSecret(w: WireSink, projectId: string): SinkWithSecret {
  return { sink: mapSink(w, projectId), secret: w.secret ? w.secret : null };
}

export function mapSinkTestResult(w: WireSinkTestResult): SinkTestResult {
  return { result: toSinkOutcome(w.result), at: w.at, held_until: w.held_until ?? null };
}
