/**
 * Pure rules of the Devices screens (#278, approved mockup docs/mockups/zeroaggro-project-workspace.html):
 * what a device's row shows, which sources belong to it, and what a failed change tells the user.
 */
import { ApiError, changeOutcomeUnknown } from '../api/errors';
import type { CollectorSummary, DeviceRole, LatestMetric, Node, Source } from '../api/types';
import type { IconName } from '../components/icons';
import { formatAgo, toMs } from './format';
import { nameFault } from './names';
import { diskPercent } from './nodes';

/** protocol.DeadMansSwitchMissedHeartbeats: a critical issue opens after this many missed heartbeats. */
export const MISSED_HEARTBEATS = 3;
/** Above this a quick bar turns to the warning colour. */
export const BAR_WARN_PCT = 80;

export const DEVICE_ROLE: Record<DeviceRole, { label: string; icon: IconName }> = {
  agent: { label: 'Agent', icon: 'server' },
  relay: { label: 'Relay', icon: 'lan' },
};

/* ───────── Liveness ───────── */

export type LiveTone = 'ok' | 'warn' | 'crit' | 'pend';
export interface Liveness {
  tone: LiveTone;
  /** The state in one or two words (never by colour alone). */
  label: string;
  /** "8s ago"; null before the first heartbeat. */
  ago: string | null;
}

export function deviceLiveness(n: Pick<Node, 'status' | 'last_seen_at'>, now: number): Liveness {
  const ms = toMs(n.last_seen_at);
  const ago = ms === null ? null : formatAgo(ms, now);
  switch (n.status) {
    case 'never_seen':
      return { tone: 'pend', label: 'Waiting for first heartbeat…', ago: null };
    case 'missing':
      return { tone: 'crit', label: 'Unreachable', ago };
    case 'late':
      return { tone: 'warn', label: 'Late', ago };
    default:
      return { tone: 'ok', label: 'Healthy', ago };
  }
}

/* ───────── Quick bars and collectors ───────── */

export interface Vitals {
  cpu: number | null;
  ram: number | null;
  /** The fullest disk. */
  disk: number | null;
}

export function deviceVitals(n: Pick<Node, 'latest' | 'disks'>): Vitals {
  const pct = (name: string) => {
    const m = n.latest.find((x: LatestMetric) => x.metric_name === name);
    return m ? Math.min(100, Math.max(0, Math.round(m.value))) : null;
  };
  return {
    cpu: pct('cpu_usage_percent'),
    ram: pct('memory_usage_percent'),
    disk: n.disks.length ? Math.max(...n.disks.map(diskPercent)) : null,
  };
}

const COLLECTOR_KINDS: Record<string, { label: string; icon: IconName }> = {
  imap: { label: 'IMAP', icon: 'imap' },
  homeassistant: { label: 'Home Assistant', icon: 'ha' },
  ping: { label: 'LAN ping', icon: 'ping' },
};
/** A collector kind for people; a kind this build doesn't know shows as sent. */
export function collectorKind(kind: string): { label: string; icon: IconName } {
  return Object.hasOwn(COLLECTOR_KINDS, kind) ? COLLECTOR_KINDS[kind]! : { label: kind, icon: 'sources' };
}

export function collectorTotals(list: readonly CollectorSummary[]): { total: number; ok: number; failing: number } {
  return list.reduce((a, c) => ({ total: a.total + c.total, ok: a.ok + c.ok, failing: a.failing + c.failing }), { total: 0, ok: 0, failing: 0 });
}

/** "3 / 3 collectors ok · IMAP 2 · Home Assistant 1". */
export function collectorLine(list: readonly CollectorSummary[]): string {
  if (!list.length) return 'No collectors reported';
  const t = collectorTotals(list);
  return [`${t.ok} / ${t.total} collectors ok`, ...list.map((c) => `${collectorKind(c.kind).label} ${c.total}`)].join(' · ');
}

/* ───────── Sources ───────── */

/** Sources that only the relay itself knows: its IMAP, Home Assistant and LAN collectors. */
export const isRelayLocal = (s: Pick<Source, 'local_only' | 'runs_on'>) => s.local_only === true || s.runs_on === 'relay';

/** The sources a device collects or that watch it. */
export function sourcesOfDevice(sources: readonly Source[], node: Pick<Node, 'id' | 'sources'>): Source[] {
  return sources.filter((s) => s.agent_id === node.id || node.sources.includes(s.id));
}

/** Sources of no device: public checks, mirrors, and dead-man's switches of jobs. Relay-local ones are listed apart. */
export function projectSources(sources: readonly Source[], nodes: readonly Pick<Node, 'id' | 'sources'>[]): Source[] {
  const bound = new Set(nodes.flatMap((n) => n.sources));
  const ids = new Set(nodes.map((n) => n.id));
  return sources.filter((s) => !isRelayLocal(s) && !bound.has(s.id) && !(s.agent_id !== null && ids.has(s.agent_id)));
}

/* ───────── Changes ───────── */

export function deviceNameProblem(name: string): string | null {
  switch (nameFault(name)) {
    case 'empty':
      return 'Enter a name for the device.';
    case 'too_long':
      return 'Use at most 100 characters.';
    case 'control':
      return 'Remove control characters.';
    case null:
      return null;
  }
}

export type DeviceAction = 'create' | 'rotate' | 'delete';
const ACTION_WHAT: Record<DeviceAction, string> = { create: 'create the device', rotate: 'rotate the token', delete: 'delete the device' };

export function describeDeviceError(err: unknown, action: DeviceAction): string {
  if (!(err instanceof ApiError)) return 'Something went wrong. Try again.';
  if (changeOutcomeUnknown(err)) return unknownOutcome(err, action);
  switch (err.code) {
    case 'plan_limit_exceeded':
      return `${err.message ? err.message.replace(/\.?$/, '.') : 'Your plan’s device limit is reached.'} Delete a device you no longer need or upgrade the plan.`;
    case 'forbidden':
      return 'Only owners and editors can change devices.';
    case 'not_found':
      return 'This device no longer exists. It was probably deleted elsewhere.';
    case 'invalid_request':
      return err.field === 'name' ? 'The cloud refused this name. Use 1–100 characters without control characters.' : 'The cloud refused the change.';
    case 'rate_limited':
      return 'Too many requests right now. Try again in a minute.';
    default:
      return `Couldn’t ${ACTION_WHAT[action]} (${err.status}).`;
  }
}

function unknownOutcome(err: ApiError, action: DeviceAction): string {
  const why = err.isNetwork ? 'The cloud didn’t answer' : err.status < 300 ? 'The cloud’s answer couldn’t be read' : `The cloud answered ${err.status}`;
  const base = `${why}, so it is unclear whether it could ${ACTION_WHAT[action]}.`;
  switch (action) {
    case 'create':
      return `${base} Check the device list before creating it again: a created device’s token is only shown in the answer, so rotate its token if it is there.`;
    case 'rotate':
      return `${base} If it did, the old token already stopped working and the new one was lost: rotate again to get a token you can copy.`;
    case 'delete':
      return `${base} The list is reloaded; check it before trying again.`;
  }
}
