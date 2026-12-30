/**
 * Demo data ported from docs/mockups/zeroaggro-dashboard.html (PROJECTS / NODES / SOURCES / SINKS).
 * Display URLs here are inert demo text; nothing is fetched from them.
 */
import { METRIC_RANGES, type BeatState, type Issue, type IssueUiMeta, type LatestMetric, type CollectorSummary, type Node, type NodeUpdate, type Project, type Severity, type Sink, type Source, type SourceType } from '../types';
import { ago, at } from './clock';
import { latestVitals } from './series';

const beats = (s: string): BeatState[] => [...s].map((c) => (c === 'o' ? 'ok' : c === 'm' ? 'miss' : 'late'));
const GB = 1e9;
const TB = 1e12;
const MB = 1e6;

function tokenHint(id: string): string {
  return [...id].reduce((a, c) => (a * 31 + c.charCodeAt(0)) % 65536, 7).toString(16).padStart(4, '0');
}

/* ───────── Projects ───────── */
export const PROJECTS: Project[] = [
  {
    id: 'home', name: 'Personal · Home', role: 'owner',
    members: [{ user_id: 'usr_alex', name: 'Alex Kramer', role: 'owner', is_you: true }],
    node_count: 4, source_count: 9, relay_url: 'http://192.168.1.50:8080', metric_ranges: METRIC_RANGES,
    ui_meta: { icon: 'home' },
  },
  {
    id: 'game', name: 'Game Server · Official', role: 'owner',
    members: [
      { user_id: 'usr_alex', name: 'Alex Kramer', role: 'owner', is_you: true },
      { user_id: 'usr_sam', name: 'Sam Rivera', role: 'editor', is_you: false },
    ],
    node_count: 2, source_count: 7, relay_url: null, metric_ranges: METRIC_RANGES,
    ui_meta: { icon: 'gamepad' },
  },
];

/* ───────── Sources ───────── */
type SourceSeed = [id: string, type: SourceType, name: string, description: string, runsOn: string, intervalSec: number | null, route: string, extra?: Partial<Source>];

function sources(projectId: string, seeds: SourceSeed[]): Source[] {
  return seeds.map(([id, type, name, description, runs_on, intervalSec, route, extra]) => ({
    id, project_id: projectId, agent_id: null, type, name, description, runs_on, interval: intervalSec ?? 'push',
    route_tags: [route], enabled: true, receiver_owned: false, auto_claimed: null, created_at: at(-100, '10:00'),
    local_only: false, loopback_allowlist: false, ...extra,
  }));
}

const LOCAL: Partial<Source> = { local_only: true };

export const SOURCES: Record<string, Source[]> = {
  home: sources('home', [
    ['src_nas_sys', 'agent', 'nas-01 · system health', 'CPU, RAM, disks, 4 folder sizes', 'agent on nas-01', 30, 'ops', { agent_id: 'nas-01' }],
    ['src_pve_sys', 'agent', 'pve-01 · system health', 'CPU, RAM, disks, 2 folder sizes', 'agent on pve-01', 30, 'ops', { agent_id: 'pve-01' }],
    ['src_gh_homewarden', 'github', 'GitHub mirror · HomeWarden', 'Open PRs and issues become standing issues', 'Cloud', 300, 'ops'],
    ['src_restic', 'heartbeat', 'restic nightly backup', 'Dead-Man’s-Switch · daily 03:00 + 2h grace', 'in.zeroaggro.com', 86400, 'ops'],
    ['src_relay_hb', 'heartbeat', 'home-relay heartbeat', '3 missed beats → critical “Home relay unreachable”', 'in.zeroaggro.com', 60, 'ops', { agent_id: 'home-relay' }],
    ['src_http_cloud', 'http', 'https://cloud.kramer.example', 'Public check · expects 200 · verified from 2 regions', 'Cloud · FSN + HEL', 60, 'ops'],
    ['src_imap', 'imap', 'IMAP rules · privacy@ mailbox', '3 rules · credentials and mail content never leave the relay', 'home-relay', 120, 'ops', LOCAL],
    ['src_ha', 'home_assistant', 'Home Assistant · attention states', '6 entities · long-lived token stored on the relay only', 'home-relay', null, 'home', LOCAL],
    ['src_lan_ping', 'ping', 'LAN ping · router, nas-01, pve-01', '1s interval ICMP on the local network', 'home-relay', 1, 'home', LOCAL],
  ]),
  game: sources('game', [
    ['src_eu1_json', 'agent', 'eu-1 · custom JSON metrics', 'http://127.0.0.1:7777/stats.json → players_online, tps', 'agent on eu-1', 15, 'game', { agent_id: 'eu-1', loopback_allowlist: true }],
    ['src_eu1_sys', 'agent', 'eu-1 · system health', 'CPU, RAM, disks, 3 folder sizes', 'agent on eu-1', 15, 'game', { agent_id: 'eu-1' }],
    ['src_eu2_json', 'agent', 'eu-2 · custom JSON metrics', 'http://127.0.0.1:7777/stats.json → players_online, tps', 'agent on eu-2', 15, 'game', { agent_id: 'eu-2', loopback_allowlist: true }],
    ['src_eu2_sys', 'agent', 'eu-2 · system health', 'CPU, RAM, disks, 3 folder sizes', 'agent on eu-2', 15, 'game', { agent_id: 'eu-2' }],
    ['src_world_backup', 'heartbeat', 'world-backup (eu-1, eu-2)', 'Dead-Man’s-Switch · hourly + 10m grace', 'in.zeroaggro.com', 3600, 'game'],
    ['src_daily_restart', 'heartbeat', 'Daily restart (eu-1)', 'Dead-Man’s-Switch · daily 05:00 + 15m grace', 'in.zeroaggro.com', 86400, 'game'],
    ['src_http_play', 'http', 'https://play.official.example/health', 'Public check · expects 200 · verified from 2 regions', 'Cloud · FSN + HEL', 60, 'game'],
  ]),
};

/* ───────── Issues ───────── */
interface OpenSeed {
  id: string; severity: Severity; route: string; source: string; key: string; title: string; detail: string;
  first: string; last: string; url?: string; meta: IssueUiMeta;
}
interface ResolvedSeed {
  id: string; severity: Severity; route: string; source: string; key: string; title: string;
  first: string; resolved: string; note?: string;
}

function openIssue(projectId: string, s: OpenSeed): Issue {
  return {
    id: `${projectId}:${s.source}:${s.key}`, project_id: projectId, source_id: s.source, stable_key: s.key,
    severity: s.severity, title: s.title, detail: s.detail, url: s.url ?? '', route_tags: [s.route],
    status: 'open', first_seen_at: s.first, last_seen_at: s.last, resolved_at: null, ui_meta: s.meta,
  };
}
function resolvedIssue(projectId: string, s: ResolvedSeed): Issue {
  return {
    id: `${projectId}:${s.source}:${s.key}`, project_id: projectId, source_id: s.source, stable_key: s.key,
    severity: s.severity, title: s.title, detail: '', url: '', route_tags: [s.route], status: 'resolved',
    first_seen_at: s.first, last_seen_at: s.resolved, resolved_at: s.resolved,
    ui_meta: s.note ? { resolution_note: s.note } : undefined,
  };
}

export const OPEN_ISSUES: Record<string, Issue[]> = {
  home: [
    openIssue('home', {
      id: 'freezer', severity: 'critical', route: 'home', source: 'src_ha', key: 'ha:binary_sensor.freezer_door',
      title: 'Freezer door open > 5m', detail: 'binary_sensor.freezer_door has been open for 7m · Kitchen',
      first: at(0, '20:35'), last: at(0, '20:42'), url: 'http://homeassistant.local:8123/history?entity_id=binary_sensor.freezer_door',
      meta: { source_label: 'Home Assistant', sink_channel: '#home-family', loud: true, message_age_hours: 0.12, update_count: 2, link_label: 'Open in Home Assistant' },
    }),
    openIssue('home', {
      id: 'nas', severity: 'warn', route: 'ops', source: 'src_nas_sys', key: 'agent:nas-01:disk:/data',
      title: 'NAS /data at 84%', detail: '6.72 TB of 8.0 TB used · warn threshold 80% · +1.2% this week',
      first: at(0, '17:38'), last: at(0, '20:42'),
      meta: { source_label: 'nas-01 · disk', sink_channel: '#ops-alerts', message_age_hours: 3.1, update_count: 6, node_id: 'nas-01', link_label: 'View nas-01 metrics' },
    }),
    openIssue('home', {
      id: 'imap', severity: 'warn', route: 'ops', source: 'src_imap', key: 'imap:rule-dsgvo:uid-8841',
      title: 'IMAP Rule: DSGVO Request', detail: '1 message matches rule “DSGVO / Auskunft” · received 14:02 · sender, subject and body stay on the relay',
      first: at(0, '14:02'), last: at(0, '20:41'), url: 'http://192.168.1.50:8080/#/home/devices',
      meta: { source_label: 'imap-local', sink_channel: '#ops-alerts', message_age_hours: 6.7, update_count: 0, link_label: 'Open on Local Relay' },
    }),
    openIssue('home', {
      id: 'gh', severity: 'info', route: 'ops', source: 'src_gh_homewarden', key: 'github:HomeWarden#pr-4',
      title: 'HomeWarden #4: bump vite', detail: 'Opened by dependabot 2d ago · checks passing',
      first: at(-2, '18:20'), last: at(0, '20:40'), url: 'https://github.example/HomeWarden/pull/4',
      meta: { source_label: 'GitHub mirror · PR', sink_channel: '#ops-alerts', message_age_hours: 4.4, rotations: 1, update_count: 3, link_label: 'Open pull request' },
    }),
  ],
  game: [
    openIssue('game', {
      id: 'tick', severity: 'warn', route: 'game', source: 'src_eu1_json', key: 'agent:eu-1:json:tps',
      title: 'EU-1 Tickrate dipped to 42 TPS', detail: 'Below 50 TPS for 6m · 94 players online · CPU 91%',
      first: at(0, '20:36'), last: at(0, '20:42'),
      meta: { source_label: 'eu-1 · 127.0.0.1 JSON', sink_channel: '#game-team', message_age_hours: 0.1, update_count: 5, node_id: 'eu-1', link_label: 'Correlate on Device Detail' },
    }),
    openIssue('game', {
      id: 'spike', severity: 'info', route: 'game', source: 'src_eu1_json', key: 'agent:eu-1:json:players_online',
      title: 'Player spike: 94/100 slots', detail: '94% capacity · +38 players in the last 25m',
      first: at(0, '20:17'), last: at(0, '20:42'),
      meta: { source_label: 'eu-1 · 127.0.0.1 JSON', sink_channel: '#game-team', message_age_hours: 0.42, update_count: 9, node_id: 'eu-1', link_label: 'Correlate on Device Detail' },
    }),
  ],
};

export const RESOLVED_ISSUES: Record<string, Issue[]> = {
  home: [
    resolvedIssue('home', { id: 'restic', severity: 'critical', route: 'ops', source: 'src_restic', key: 'heartbeat:restic-nightly', title: 'Dead-Man’s-Switch: restic nightly backup overdue', first: at(0, '03:15'), resolved: at(0, '05:02') }),
    resolvedIssue('home', { id: '502', severity: 'critical', route: 'ops', source: 'src_http_cloud', key: 'http:cloud.kramer.example', title: 'https://cloud.kramer.example → 502 Bad Gateway', first: at(-1, '22:08'), resolved: at(-1, '22:14') }),
    resolvedIssue('home', { id: 'pve-ram', severity: 'warn', route: 'ops', source: 'src_pve_sys', key: 'agent:pve-01:ram', title: 'pve-01 RAM at 93%', first: at(-2, '15:58'), resolved: at(-2, '16:40') }),
    resolvedIssue('home', { id: 'washer', severity: 'info', route: 'home', source: 'src_ha', key: 'ha:sensor.washing_machine', title: 'Washing machine finished', first: at(-2, '10:40'), resolved: at(-2, '11:05') }),
    resolvedIssue('home', { id: 'hw3', severity: 'info', route: 'ops', source: 'src_gh_homewarden', key: 'github:HomeWarden#pr-3', title: 'HomeWarden #3: fix relay reconnect', first: at(-6, '19:31'), resolved: at(-3, '19:31'), note: 'merged' }),
  ],
  game: [
    resolvedIssue('game', { id: 'eu2-hb', severity: 'critical', route: 'game', source: 'src_world_backup', key: 'heartbeat:eu-2-agent', title: 'EU-2 agent heartbeat missed (3×)', first: at(-1, '04:03'), resolved: at(-1, '04:07'), note: 'restart' }),
    resolvedIssue('game', { id: 'play-timeout', severity: 'critical', route: 'game', source: 'src_http_play', key: 'http:play.official.example', title: 'https://play.official.example/health → timeout', first: at(-4, '21:46'), resolved: at(-4, '21:48') }),
    resolvedIssue('game', { id: 'eu1-logs', severity: 'warn', route: 'game', source: 'src_eu1_sys', key: 'agent:eu-1:folder:/srv/game/logs', title: 'EU-1 /srv/game/logs at 9.8 GB', first: at(-5, '11:15'), resolved: at(-5, '13:20') }),
  ],
};

/* ───────── Nodes ───────── */
type DiskSeed = [mount: string, used: number, total: number, warnPct?: number, fullInDays?: number];
type FolderSeed = [path: string, size: number, delta: number];
type BeatSeed = [name: string, rule: string, last: string | null, history: string, next?: string];
/** The agent's version and what its self-updater last reported (protocol.UpdateStatus); null = no report. */
type VersionSeed = [agentVersion: string, update: Partial<NodeUpdate> | null];

const update = (u: Partial<NodeUpdate>): NodeUpdate => ({
  component: '', current_version: '', mode: 'notify', channel: 'stable', state: 'up_to_date', available_version: '',
  security_forced: false, last_check_at: ago(25 * 60), last_error: '', rolled_back_from: '', ...u,
});

function node(
  projectId: string, id: string, kind: string, [agentVersion, upd]: VersionSeed, lastSeenSec: number, intervalSec: number, range: Node['default_range'], summary: string,
  disks: DiskSeed[], folders: FolderSeed[], hbs: BeatSeed[],
): Node {
  return {
    id, project_id: projectId, name: id, role: RELAY_COLLECTORS[id] ? 'relay' : 'agent', kind, agent_version: agentVersion, update: upd ? update(upd) : null,
    status: 'ok', interval_sec: intervalSec, last_seen_at: ago(lastSeenSec), next_due_at: null,
    default_range: range, summary, token_hint: tokenHint(id), open_issues: null, worst_severity: null,
    sources: (SOURCES[projectId] ?? []).filter((s) => s.agent_id === id).map((s) => s.id),
    collectors: RELAY_COLLECTORS[id] ?? [], latest: latestOf(projectId, id, disks, folders),
    disks: disks.map(([mount, used, total, warn, full]) => ({ key: mount, mount, used_bytes: used, total_bytes: total, warn_pct: warn ?? null, full_in_days: full ?? null })),
    folders: folders.map(([path, size, delta]) => ({ path, size_bytes: size, delta_7d_bytes: delta })),
    heartbeats: hbs.map(([name, rule, last, history, next]) => {
      const h = beats(history);
      return { name, rule, state: h.at(-1) ?? null, last_seen_at: last, next_due_at: next ?? null, history: h };
    }),
  };
}

/** The newest CPU and RAM samples, as series.ts pins its last bucket (eu-2's CPU and RAM are not pinned). */
const VITALS: Record<string, [cpu: number, ram: number]> = {
  'nas-01': [9, 61], 'pve-01': [18, 71], 'relay-updater': [2, 24], 'eu-1': [91, 71], 'eu-2': [30, 51],
};
/** The newest custom JSON numbers. */
const CUSTOM: Record<string, Record<string, number>> = { 'eu-1': { players_online: 94, tps: 42 }, 'eu-2': { players_online: 31, tps: 60 } };

/** config.DiskSlug without the hash: "/srv/game" → "srv_game". */
const slug = (path: string) => path.toLowerCase().replace(/[^a-z0-9]+/g, '_').replace(/^_+|_+$/g, '') || 'root';

/** Every metric the device reports, as `latest` lists them. */
function latestOf(projectId: string, id: string, disks: readonly DiskSeed[], folders: readonly FolderSeed[]): LatestMetric[] {
  const v = VITALS[id];
  if (!v) return [];
  const source = (kind: 'sys' | 'json') => (SOURCES[projectId] ?? []).find((s) => s.agent_id === id && s.id.endsWith(`_${kind}`))?.id ?? `host/${id}`;
  const one = (source_id: string, metric_name: string, value: number): LatestMetric => ({ source_id, metric_name, time: ago(8), value });
  const sys = source('sys');
  return [
    ...latestVitals(id, sys, ago(8), v[0], v[1]),
    ...disks.flatMap(([mount, used, total]) => [
      one(sys, `disk_${slug(mount)}_usage_percent`, (used / total) * 100),
      one(sys, `disk_${slug(mount)}_used_bytes`, used),
      one(sys, `disk_${slug(mount)}_total_bytes`, total),
    ]),
    ...folders.map(([path, size]) => one(sys, `folder_${slug(path)}_size_bytes`, size)),
    ...Object.entries(CUSTOM[id] ?? {}).map(([name, value]) => one(source('json'), name, value)),
  ];
}

const RELAY_COLLECTORS: Record<string, CollectorSummary[]> = {
  'home-relay': [
    { kind: 'imap', total: 1, ok: 1, failing: 0 },
    { kind: 'homeassistant', total: 1, ok: 1, failing: 0 },
    { kind: 'ping', total: 1, ok: 1, failing: 0 },
  ],
};

const OK32 = 'oooooooooooooooooooooooooooooooo';

// Versions against a stable release v0.3.2. Every update state below is one a real receiver shows
// without a version or update issue (same minor, feed or download errors), so no health badge is missing.

export const NODES: Record<string, Node[]> = {
  home: [
    node('home', 'nas-01', 'NAS · Linux arm64', ['v0.3.2', {}], 8, 30, '24h', 'CPU 9% · RAM 61%',
      [['/', 23.1 * GB, 58 * GB], ['/data', 6.72 * TB, 8 * TB, 80, 77], ['/mnt/usb-backup', 2.1 * TB, 4 * TB]],
      [['/data/media', 4.31 * TB, 12 * GB], ['/data/backups/restic', 1.62 * TB, 48 * GB], ['/data/photos', 412 * GB, 1.3 * GB], ['/data/docker', 96 * GB, 0.4 * GB]],
      [['Agent heartbeat', 'every 30s · critical after 3 missed', ago(8), OK32],
        ['restic nightly backup', 'Dead-Man’s-Switch · daily 03:00 + 2h grace', at(0, '03:41'), 'oooooooooooooooooooooooooooooolo', at(1, '05:00')],
        ['zfs scrub', 'Dead-Man’s-Switch · monthly + 3d grace', at(-10, '04:12'), 'oooooooooooo']]),
    node('home', 'pve-01', 'Proxmox host · Linux amd64', ['v0.3.1', { mode: 'auto', state: 'error', last_error: 'feed_unreachable' }], 11, 30, '24h', 'CPU 18% · RAM 71%',
      [['/', 41 * GB, 96 * GB], ['local-zfs', 212 * GB, 460 * GB]],
      [['/var/lib/vz/dump', 88 * GB, 6.1 * GB], ['/var/lib/vz/template', 14 * GB, 0]],
      [['Agent heartbeat', 'every 30s · critical after 3 missed', ago(11), OK32],
        ['vzdump weekly', 'Dead-Man’s-Switch · weekly Sun 02:00 + 4h grace', at(-5, '02:52'), 'oooooooooooo', at(2, '06:00')]]),
    node('home', 'home-relay', 'zeroaggro-relay · Docker on pve-01 · 192.168.1.50', ['v0.3.2', null], 22, 60, '24h', 'CPU 2% · RAM 24%',
      [['/', 1.9 * GB, 8 * GB]],
      [['/var/lib/zeroaggro/relay.db', 212 * MB, 9 * MB]],
      [['Relay → Cloud heartbeat', 'every 60s · Cloud opens a critical issue after 3 missed', ago(22), OK32],
        ['LAN agents → relay', 'fallback_url http://192.168.1.50:8080 · standby · 4 agents ready', ago(22), OK32]]),
    // The host updater (ADR 0010) of home-relay: it reports the relay's version; its own is agent_version.
    node('home', 'relay-updater', 'zeroaggro-updater · Docker on pve-01', ['v0.3.2', { component: 'relay', current_version: 'v0.3.2', mode: 'auto' }], 40, 300, '24h', 'CPU 2% · RAM 24%',
      [], [],
      [['Agent heartbeat', 'every 5m · critical after 3 missed', ago(40), OK32]]),
  ],
  game: [
    node('game', 'eu-1', 'Game server · Linux amd64 · Falkenstein', ['v0.3.1', { state: 'available', available_version: 'v0.3.2' }], 4, 15, '6h', '94/100 players · 42 TPS',
      [['/', 97.6 * GB, 160 * GB], ['/srv/game', 158 * GB, 320 * GB]],
      [['/srv/game/backups', 112 * GB, 7.7 * GB], ['/srv/game/world', 38.4 * GB, 1.1 * GB], ['/srv/game/logs', 6.1 * GB, 2.3 * GB]],
      [['Agent heartbeat', 'every 15s · critical after 3 missed', ago(4), OK32],
        ['world-backup', 'Dead-Man’s-Switch · hourly + 10m grace', at(0, '20:00'), OK32, at(0, '21:10')],
        ['Daily restart', 'Dead-Man’s-Switch · daily 05:00 + 15m grace', at(0, '05:04'), 'oooooooooooooooooooooooooooooo']]),
    node('game', 'eu-2', 'Game server · Windows Server 2022 · Helsinki', ['v0.3.1', { mode: 'auto', state: 'error', last_error: 'download_timeout', available_version: 'v0.3.2' }], 9, 15, '6h', '31/100 players · 60 TPS',
      [['C:\\', 71 * GB, 200 * GB], ['D:\\game', 96 * GB, 300 * GB]],
      [['D:\\game\\backups', 61 * GB, 4 * GB], ['D:\\game\\world', 29.8 * GB, 0.6 * GB], ['D:\\game\\logs', 2.2 * GB, 0.7 * GB]],
      [['Agent heartbeat', 'every 15s · critical after 3 missed', ago(9), 'ooooooooooooooooooooooommmoooooo'],
        ['world-backup', 'Dead-Man’s-Switch · hourly + 10m grace', at(0, '20:01'), OK32, at(0, '21:10')]]),
  ],
};

/* ───────── Sinks (docs/mockups/zeroaggro-sinks.html, the built types only) ───────── */
const NO_STATUS = { last_delivered_at: null, last_error: null, held_until: null };
const sink = (projectId: string, s: Partial<Sink> & Pick<Sink, 'id' | 'type' | 'name' | 'route_tags'>): Sink => ({
  project_id: projectId, enabled: true, min_severity: 'info', created_at: at(-9, '10:00'),
  telegram: null, webhook: null, email: null, ntfy: null, gotify: null, pushover: null, status: NO_STATUS, ...s,
});

export const SINKS: Record<string, Sink[]> = {
  home: [
    sink('home', { id: 'telegram:-1002184220913', type: 'telegram', name: '#ops-alerts', route_tags: ['ops'],
      telegram: { chat_id: -1002184220913, bot_token: '••••k3Qx' }, ui_meta: { group_label: 'Home Ops · 1 member' },
      status: { ...NO_STATUS, last_delivered_at: ago(120) } }),
    sink('home', { id: 'telegram:-1002317745120', type: 'telegram', name: '#home-family', route_tags: ['home'],
      telegram: { chat_id: -1002317745120, bot_token: '••••k3Qx' }, ui_meta: { group_label: 'Family · 3 members' },
      status: { ...NO_STATUS, last_delivered_at: ago(420) } }),
    sink('home', { id: 'email:5c2rq7m0y4k1vd8n3x9tbh6wfa', type: 'email', name: 'Ops mail', route_tags: ['ops'], min_severity: 'warn', created_at: at(-2, '09:12'),
      email: { transport: 'cloud', members: ['usr_alex'], to: [], smtp: null },
      status: { ...NO_STATUS, last_delivered_at: ago(3 * 3600) } }),
    sink('home', { id: 'webhook:0h6d2n8t4q1m7w3c9x5r2k8b1z', type: 'webhook', name: 'n8n automation', route_tags: ['home', 'ops'], created_at: at(-7, '16:40'),
      webhook: { url: 'https://n8n.kramer.example/webhook/zeroaggro', secret: '••••9f2c' },
      status: { ...NO_STATUS, last_delivered_at: at(0, '18:02'), last_error: { at: at(0, '18:20'), kind: 'timeout' } } }),
    sink('home', { id: 'email:7t2w9e4r1y6u3i8o5p0a2s7d4f', type: 'email', name: 'Backup mailbox', route_tags: [], enabled: false, min_severity: 'critical', created_at: at(-27, '11:00'),
      email: { transport: 'smtp', members: [], to: ['ops@kramer.example'],
        smtp: { host: 'smtp.kramer.example', port: 587, tls: 'starttls', username: 'alerts@kramer.example', password_set: true, from: 'ZeroAggro <alerts@kramer.example>' } },
      status: { ...NO_STATUS, last_delivered_at: at(-27, '11:05') } }),
  ],
  game: [
    sink('game', { id: 'telegram:-1002450019382', type: 'telegram', name: '#game-team', route_tags: ['game'],
      telegram: { chat_id: -1002450019382, bot_token: '••••P2vw' }, ui_meta: { group_label: 'Official Server Team · 2 members' },
      status: { ...NO_STATUS, last_delivered_at: ago(60) } }),
    sink('game', { id: 'webhook:8b3n6m1q4w7e2r9t5y0u3i6o8p', type: 'webhook', name: 'Status page', route_tags: ['game'], min_severity: 'warn', created_at: at(-5, '14:30'),
      webhook: { url: 'https://status.official.example/hooks/zeroaggro', secret: '••••Zp0w' },
      status: { last_delivered_at: at(0, '20:41'), last_error: { at: at(0, '20:41'), kind: 'rate_limited' }, held_until: at(0, '20:51') } }),
  ],
};
