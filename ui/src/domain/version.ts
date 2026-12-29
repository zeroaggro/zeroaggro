/**
 * The node version badge (#115). The version rules live in public/pkg/fleet, which raises the
 * receiver's version issues on `zeroaggro/ver/<agent ID>`; the badge only reads those issues and the
 * agent's own update report, and never compares versions itself.
 */
import { versionSourceId } from '../api/map';
import type { Issue, Node, NodeUpdate } from '../api/types';
import { sortBySeverity, worstSeverity } from './severity';

/** Neutral, or the severity palette's warn / crit. */
export type VersionTone = 'neutral' | 'warn' | 'crit';

export interface VersionBadge {
  /** The monospace text: the version, or "<component> <version>" for a host updater. */
  text: string;
  tone: VersionTone;
  /** The tooltip: the text, the version issues' titles, the reported update problem. */
  detail: string;
  /** The state in words for assistive tech, e.g. "version v1.2.0, outdated" (never by colour alone). */
  label: string;
}

/** The stable keys public/pkg/fleet raises on the version source (fleet.Key*, evaluate.go). */
export const VERSION_KEY = {
  /** The agent, or a host updater's managed service, runs an outdated release. */
  outdated: 'version:outdated',
  /** A host updater's own binary is outdated. */
  updaterOutdated: 'version:updater_outdated',
  /** The agent speaks a protocol the receivers accept only during the deprecation window. */
  protocolDeprecated: 'version:protocol_deprecated',
  /** The receiver refused the agent with 426 upgrade_required. */
  protocolRefused: 'version:protocol_refused',
} as const;

/** What each version issue is about, in words; a key this build does not know is a "version issue". */
const KEY_WORDS: Readonly<Record<string, string>> = {
  [VERSION_KEY.outdated]: 'outdated',
  [VERSION_KEY.updaterOutdated]: 'updater outdated',
  [VERSION_KEY.protocolDeprecated]: 'protocol deprecated',
  [VERSION_KEY.protocolRefused]: 'protocol refused',
};

/** Update states that mean the last update did not go through (the agent raises their issue itself). */
const FAILED: Readonly<Record<string, (u: NodeUpdate) => string>> = {
  error: (u) => (u.last_error ? `update failed (${u.last_error})` : 'update failed'),
  rolled_back: (u) => (u.rolled_back_from ? `update rolled back from ${u.rolled_back_from}` : 'update rolled back'),
  blocked: () => 'update blocked',
};

type BadgeIssue = Pick<Issue, 'source_id' | 'stable_key' | 'severity' | 'title' | 'status'>;

function issueWords(i: BadgeIssue): string {
  const word = Object.hasOwn(KEY_WORDS, i.stable_key) ? KEY_WORDS[i.stable_key]! : 'version issue';
  return i.severity === 'critical' ? `${word} (critical)` : word;
}

/**
 * The badge of a node, from its open issues and its update report; null for a node that never
 * reported a version.
 *   - crit: an open critical issue on the node's version source, or a pending security release;
 *   - warn: an open warn issue there, or an update in `error`, `rolled_back` or `blocked`;
 *   - neutral otherwise (an info issue or an unknown state included).
 * `issues` is null while the open issues are loading or failed to load: the receiver may hold a
 * version issue then, so the badge claims nothing from issues and never "up to date". The agent's
 * own report (a pending security release, a failed update) still counts: it needs no issue list.
 */
export function versionBadge(node: Pick<Node, 'id' | 'agent_version' | 'update'>, issues: readonly BadgeIssue[] | null): VersionBadge | null {
  if (!node.agent_version) return null;
  const u = node.update;
  // A host updater reports the service it updates; its own version is agent_version.
  const host = u?.component ? u : null;
  const text = host ? [host.component, host.current_version].filter(Boolean).join(' ') : node.agent_version;
  const what = host ? `${host.component} version ${host.current_version || 'unknown'}` : `version ${node.agent_version}`;
  const updater = host ? [`updater ${node.agent_version}`] : [];

  const source = versionSourceId(node.id);
  const own = issues ? sortBySeverity(issues.filter((i) => i.source_id === source && i.status === 'open')) : [];
  const worst = worstSeverity(own);
  const failed = u && Object.hasOwn(FAILED, u.state) ? FAILED[u.state]!(u) : null;
  const forced = !!u?.security_forced;
  const tone: VersionTone = worst === 'critical' || forced ? 'crit' : worst === 'warn' || failed ? 'warn' : 'neutral';

  const pending = forced && worst !== 'critical';
  const notes = own.map((i) => i.title);
  if (pending) notes.push(u!.available_version ? `security update ${u!.available_version}` : 'security update pending');
  if (failed) notes.push(failed);

  const states = own.map(issueWords);
  if (pending) states.push('security update required');
  if (failed) states.push(failed);
  if (!states.length && issues && u?.state === 'up_to_date') states.push('up to date');
  return { text, tone, detail: [text, ...notes, ...updater].join(' · '), label: states.length ? `${what}, ${states.join('; ')}` : what };
}
