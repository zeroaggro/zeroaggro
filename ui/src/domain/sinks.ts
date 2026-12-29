/**
 * Pure rules of Sinks & Routing (ADR 0011; approved mockup docs/mockups/zeroaggro-sinks.html):
 * the sink-type catalog and its Built/Planned split, what a sink's status and a test result say,
 * and which standing issues a sink holds. The form's draft and payload rules are in sinkForm.ts.
 */
import type { Issue, Project, Severity, Sink, SinkOutcome } from '../api/types';
import type { IconName } from '../components/icons';
import { formatAgo, formatWhen, hostOf, toMs } from './format';
import { isShared } from './project';
import { compareSeverity, normalizeSeverity, sortBySeverity } from './severity';

/** Display-only public origins (not fetched): the dashboard + API host and the ingest host. */
export const CLOUD_ORIGIN = 'https://app.zeroaggro.com';
export const INGEST_ORIGIN = 'https://in.zeroaggro.com';

/** Telegram refuses deletes after 48h; ZeroAggro re-posts silently at 44h. */
export const ROTATE_AT_HOURS = 44;
export const TELEGRAM_DELETE_LIMIT_HOURS = 48;

/** Tests a sink gets per hour (delivery.TestMax); the project has 30 (TestProjectMax). */
export const SINK_TESTS_PER_HOUR = 10;

/* ───────── Catalog ───────── */

/** What the target does when an issue updates or resolves; `good` ones mirror the standing set. */
export interface SinkCap {
  label: string;
  good: boolean;
}

export interface SinkTypeInfo {
  type: string;
  label: string;
  icon: IconName;
  blurb: string;
  caps: SinkCap[];
  /** Runs on the relay only (its credentials never reach Cloud). */
  relayOnly: boolean;
}

const cap = (label: string, good: boolean): SinkCap => ({ label, good });

/**
 * Every sink type the mockup lists, in its order. Which ones are built comes from the server
 * (`sink_types`), never from here; a type the server offers that this build doesn't know still
 * shows (sinkTypeInfo's fallback).
 */
export const SINK_CATALOG: readonly SinkTypeInfo[] = [
  { type: 'telegram', label: 'Telegram', icon: 'send', relayOnly: false, blurb: 'A bot posts to a group or channel, edits in place and deletes on resolve.', caps: [cap('Edits in place', true), cap('Deletes on resolve', true)] },
  { type: 'email', label: 'Email', icon: 'imap', relayOnly: false, blurb: 'One mail when an issue opens, escalates and resolves, threaded per issue.', caps: [cap('Replies in thread', true), cap('Resolve mail in thread', true)] },
  { type: 'webhook', label: 'Webhook', icon: 'webhook', relayOnly: false, blurb: 'Signed JSON POST of every issue change to your endpoint.', caps: [cap('POST per change', false), cap('POST on resolve', false)] },
  { type: 'ntfy', label: 'ntfy', icon: 'bell', relayOnly: false, blurb: 'Push to a topic on ntfy.sh or a public ntfy server.', caps: [cap('Push on escalation', false), cap('Cleared on resolve', false)] },
  { type: 'gotify', label: 'Gotify', icon: 'message', relayOnly: false, blurb: 'Push through your public Gotify server with an app token.', caps: [cap('Push on escalation', false), cap('Resolve notice', false)] },
  { type: 'pushover', label: 'Pushover', icon: 'phone', relayOnly: false, blurb: 'Push to the Pushover app; emergency priority only if you opt in.', caps: [cap('Push on escalation', false), cap('Resolve notice', false)] },
  { type: 'discord', label: 'Discord', icon: 'chat', relayOnly: false, blurb: 'Posts through a channel webhook or a bot; edits and deletes its message.', caps: [cap('Edits in place', true), cap('Deletes on resolve', true)] },
  { type: 'slack', label: 'Slack', icon: 'hash', relayOnly: false, blurb: 'A bot edits and deletes its message. Incoming webhooks can only post.', caps: [cap('Edits in place', true), cap('Deletes on resolve', true)] },
  { type: 'matrix', label: 'Matrix', icon: 'brackets', relayOnly: false, blurb: 'Posts to a room, edits with m.replace and redacts on resolve.', caps: [cap('Edits in place', true), cap('Redacts on resolve', true)] },
  { type: 'homeassistant', label: 'Home Assistant', icon: 'ha', relayOnly: true, blurb: 'Persistent notification per issue, plus an optional phone push on critical.', caps: [cap('Edits in place', true), cap('Dismissed on resolve', true)] },
];

/** The catalog entry of `type`; an unknown type gets a neutral one named after it. */
export function sinkTypeInfo(type: string): SinkTypeInfo {
  return SINK_CATALOG.find((t) => t.type === type) ?? { type, label: type, icon: 'send', blurb: '', caps: [], relayOnly: false };
}

export interface PickerGroups {
  /** The types this server creates, catalog order first, then any the catalog doesn't know. */
  built: SinkTypeInfo[];
  /** Every other cloud catalog type, shown disabled. */
  planned: SinkTypeInfo[];
  /**
   * Relay-only types: built, but configured in the relay's config file, never through Cloud
   * (the server's `sink_types` never lists them). Picking one opens the relay explainer.
   */
  relay: SinkTypeInfo[];
}

/** The type picker's groups: Built is exactly what the server's `sink_types` lists. */
export function pickerGroups(sinkTypes: readonly string[]): PickerGroups {
  const offered = new Set(sinkTypes);
  const cloud = SINK_CATALOG.filter((t) => !t.relayOnly);
  const built = cloud.filter((t) => offered.has(t.type));
  for (const t of sinkTypes) if (!SINK_CATALOG.some((c) => c.type === t)) built.push(sinkTypeInfo(t));
  return { built, planned: cloud.filter((t) => !offered.has(t.type)), relay: SINK_CATALOG.filter((t) => t.relayOnly) };
}

/* ───────── Relay sinks (explainer only: Cloud stores nothing about them) ───────── */

/** What the relay explainer explains: a relay-only kind, or a target on a private address. */
export type RelayExplainerTarget = 'homeassistant' | 'lan';

/** Which explainer a relay-only catalog type opens: its own, or the generic one for a target on your network. */
export function relayExplainerTarget(type: string): RelayExplainerTarget {
  return type === 'homeassistant' ? 'homeassistant' : 'lan';
}

/**
 * The `sinks[]` entry the explainer shows, with the keys the relay reads (#147 plan; ntfy from
 * docs/relay-operations.md "Sinks"). The relay's kind name is `home_assistant`.
 */
export function relaySinkSnippet(target: RelayExplainerTarget): string {
  if (target === 'homeassistant') {
    return `"sinks": [{
  "id": "ha", "type": "home_assistant", "name": "Home Assistant notifications", "route_tags": ["home"],
  "home_assistant": { "collector": "home", "notify_service": "notify.mobile_app_pixel_8" }
}]`;
  }
  return `"sinks": [{
  "id": "phones", "type": "ntfy", "name": "Phones (ntfy on the NAS)", "route_tags": ["home"],
  "ntfy": { "server_url": "http://nas.home.arpa:8090", "topic": "zeroaggro-home",
            "token_file": "/etc/zeroaggro/ntfy-token" }
}]`;
}

/* ───────── Names and summaries ───────── */

/** The name to show: the display name, else something that identifies the target. */
export function sinkDisplayName(s: Sink): string {
  if (s.name) return s.name;
  // Only the relay's legacy telegram chats have no name; their ID is "telegram:<chat ID>".
  if (s.relay) return `${sinkTypeInfo(s.type).label} chat ${s.id.slice(s.id.indexOf(':') + 1)}`;
  if (s.telegram) return `Telegram chat ${s.telegram.chat_id}`;
  if (s.webhook) return hostOf(s.webhook.url) || 'Webhook';
  if (s.ntfy) return `ntfy ${s.ntfy.topic}`;
  if (s.gotify) return `Gotify · ${hostOf(s.gotify.server_url) || 'server'}`;
  if (s.pushover) return s.pushover.device ? `Pushover · ${s.pushover.device}` : 'Pushover';
  return `${sinkTypeInfo(s.type).label} sink`;
}

const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? '' : 's'}`;

/** The card's second line: type plus where it delivers; for a relay sink its ID, which `-test-sink` takes. */
export function sinkSummary(s: Sink): string {
  const label = sinkTypeInfo(s.type).label;
  if (s.relay) return `${label} · ${s.id}`;
  if (s.telegram) return s.ui_meta?.group_label ? `${label} · ${s.ui_meta.group_label}` : `${label} · chat ${s.telegram.chat_id}`;
  if (s.webhook) return `${label} · ${hostOf(s.webhook.url) || s.webhook.url}`;
  if (s.email) {
    if (s.email.transport === 'cloud') return `${label} · ${plural(s.email.members.length, 'member')} · via ZeroAggro mail`;
    return `${label} · ${plural(s.email.to.length, 'recipient')} · via ${s.email.smtp?.host || 'SMTP'}`;
  }
  if (s.ntfy) return `${label} · ${hostOf(s.ntfy.server_url) || s.ntfy.server_url}/${s.ntfy.topic}`;
  if (s.gotify) return `${label} · ${hostOf(s.gotify.server_url) || s.gotify.server_url}`;
  if (s.pushover) return `${label} · ${s.pushover.device ? `device ${s.pushover.device}` : 'all devices'}`;
  return label;
}

/** The host a test connects to, for the result text. */
export function sinkTarget(s: Sink): string {
  if (s.telegram) return 'api.telegram.org';
  if (s.webhook) return hostOf(s.webhook.url) || 'the endpoint';
  if (s.email) return s.email.transport === 'cloud' ? 'ZeroAggro mail' : s.email.smtp?.host || 'the SMTP server';
  if (s.ntfy) return hostOf(s.ntfy.server_url) || 'the ntfy server';
  if (s.gotify) return hostOf(s.gotify.server_url) || 'the Gotify server';
  if (s.pushover) return 'api.pushover.net';
  return sinkTypeInfo(s.type).label;
}

/** The secret that a refused login points at, per type. */
export function secretName(type: string): string {
  return { telegram: 'bot token', email: 'SMTP password', ntfy: 'access token', gotify: 'app token', pushover: 'API token or user key' }[type] ?? 'token';
}

/* ───────── Severity threshold ───────── */

export const MIN_SEVERITY_OPTIONS: readonly { value: Severity; label: string }[] = [
  { value: 'info', label: 'All · info and up' },
  { value: 'warn', label: 'Warn and up' },
  { value: 'critical', label: 'Critical only' },
];

/** The short badge of a threshold above info ("warn+", "crit only"); null for info. */
export function minSeverityBadge(min: Severity): string | null {
  const n = normalizeSeverity(min);
  return n === 'warn' ? 'warn+' : n === 'critical' ? 'crit only' : null;
}

/* ───────── Routing ───────── */

/**
 * Whether a new occurrence of `issue` opens at the sink (public/pkg/sink Route.Receives): an empty
 * tag set matches every issue, otherwise any common tag does, and the severity reaches the threshold.
 */
export function sinkReceives(s: Pick<Sink, 'route_tags' | 'min_severity'>, issue: Pick<Issue, 'route_tags' | 'severity'>): boolean {
  const admits = s.route_tags.length === 0 || issue.route_tags.some((r) => s.route_tags.includes(r));
  return admits && compareSeverity(issue.severity, s.min_severity) <= 0;
}

/** Whether the sink gets every issue whatever its tags. The relay's fallback chat gets only the unmatched ones. */
export function receivesEveryTag(s: Pick<Sink, 'route_tags' | 'relay'>): boolean {
  return s.route_tags.length === 0 && !s.relay?.fallback;
}

/** Open issues the sink receives, worst first. */
export function sinkMessages(s: Pick<Sink, 'route_tags' | 'min_severity'>, open: readonly Issue[]): Issue[] {
  return sortBySeverity(open.filter((i) => sinkReceives(s, i)));
}

/** The message that rotates next: the oldest one. */
export function nextRotation(messages: readonly Issue[]): { issue: Issue; inHours: number } | null {
  let best: Issue | null = null;
  for (const m of messages) {
    const age = m.ui_meta?.message_age_hours;
    if (age === undefined) continue;
    if (!best || age > (best.ui_meta?.message_age_hours ?? -1)) best = m;
  }
  if (!best) return null;
  return { issue: best, inHours: Math.max(0, Math.round(ROTATE_AT_HOURS - (best.ui_meta?.message_age_hours ?? 0))) };
}

export interface RouteRow {
  tag: string;
  sinks: Sink[];
}

/** Route tag → its sinks, for every tag a sink or an open issue names, sorted. */
export function routeRows(sinks: readonly Sink[], open: readonly Issue[]): RouteRow[] {
  const tags = [...new Set([...sinks.flatMap((s) => s.route_tags), ...open.flatMap((i) => i.route_tags)])].sort();
  return tags.map((tag) => ({ tag, sinks: sinks.filter((s) => s.route_tags.includes(tag)) }));
}

export interface ForeignRoute {
  route: string;
  channel: string;
  projectName: string;
}

/**
 * Routes that have a Telegram sink in another *shared* project but none here, to make the
 * isolation explicit. Private projects are never hinted from a shared one.
 */
export function foreignRoutes(current: Project, local: readonly Sink[], others: readonly { project: Project; sinks: readonly Sink[] }[]): ForeignRoute[] {
  const here = new Set(local.flatMap((s) => s.route_tags));
  const out: ForeignRoute[] = [];
  for (const { project, sinks } of others) {
    if (project.id === current.id || !isShared(project)) continue;
    for (const t of sinks.filter((s) => s.type === 'telegram')) {
      for (const r of t.route_tags) {
        if (!here.has(r)) out.push({ route: r, channel: sinkDisplayName(t), projectName: project.name });
      }
    }
  }
  return out;
}

/* ───────── Error kinds, status and test results ───────── */

export type SinkTone = 'ok' | 'warn' | 'crit';

export interface SinkOutcomeInfo {
  tone: SinkTone;
  icon: IconName;
  /** Heading of a test result. */
  title: string;
  /** The short form on a card ("Failing · timeout"). */
  short: string;
  /** A permanent failure: the cloud's delivery worker backs off up to an hour. */
  permanent: boolean;
}

const OUTCOMES: Record<SinkOutcome, SinkOutcomeInfo> = {
  ok: { tone: 'ok', icon: 'check', title: 'Delivered', short: 'delivered', permanent: false },
  blocked_address: { tone: 'crit', icon: 'ban', title: 'Blocked: private address', short: 'private address blocked', permanent: true },
  unreachable: { tone: 'crit', icon: 'cloud-off', title: 'Unreachable', short: 'unreachable', permanent: false },
  timeout: { tone: 'warn', icon: 'clock', title: 'Timed out', short: 'timeout', permanent: false },
  tls_error: { tone: 'crit', icon: 'lock', title: 'TLS error', short: 'TLS error', permanent: true },
  auth_failed: { tone: 'crit', icon: 'key', title: 'Authentication failed', short: 'auth failed', permanent: true },
  not_found: { tone: 'crit', icon: 'crit', title: 'Not found', short: 'not found', permanent: true },
  rate_limited: { tone: 'warn', icon: 'clock', title: 'Rate limited', short: 'rate limited', permanent: false },
  rejected: { tone: 'crit', icon: 'crit', title: 'Rejected', short: 'rejected', permanent: true },
  server_error: { tone: 'warn', icon: 'warn', title: 'Server error', short: 'server error', permanent: false },
  invalid_config: { tone: 'crit', icon: 'crit', title: 'Invalid settings', short: 'invalid settings', permanent: true },
  unknown: { tone: 'crit', icon: 'crit', title: 'Failed', short: 'failed', permanent: false },
};

export function outcomeInfo(kind: SinkOutcome): SinkOutcomeInfo {
  return OUTCOMES[kind] ?? OUTCOMES.unknown;
}

/**
 * What a test result says, per kind. The server never sends error text (it can name hosts and
 * addresses), so every sentence is ours; `target` is the host we already know from the config.
 * `heldUntil` is set for a rate-limited result.
 */
export function testResultText(kind: SinkOutcome, s: Sink, heldUntilText: string | null): string {
  const target = sinkTarget(s);
  switch (kind) {
    case 'ok':
      return `${target} accepted the test.${s.type === 'webhook' ? ' Event sink.test, signed like every delivery.' : ''}`;
    case 'blocked_address':
      return `${target} resolves to a private, loopback, link-local or reserved address. Cloud never connects to those, not even through DNS tricks, and won’t retry. A target on your network needs your relay.`;
    case 'timeout':
      return `${target} didn’t answer in time. Deliveries keep retrying with backoff.`;
    case 'auth_failed':
      return s.type === 'webhook'
        ? `${target} answered 401 or 403. Your receiver refused the request; ZeroAggro authenticates by signature, not credentials.`
        : `${target} refused the credentials. Replace the ${secretName(s.type)}, save, then test again.`;
    case 'rate_limited':
      if (s.type === 'pushover')
        return `${target} answered 429: the Pushover app’s monthly message quota is used up. It resets on the 1st of the month; until then deliveries are held and retried.`;
      return heldUntilText
        ? `${target} asked to slow down (429). The sink is held until ${heldUntilText}; deliveries then continue and nothing is lost.`
        : `${target} asked to slow down (429). Deliveries continue after its wait.`;
    case 'not_found':
      if (s.type === 'ntfy') return `${target} answered 404 Not Found. Check the topic.`;
      break;
    default:
      break;
  }
  return `The test failed (${outcomeInfo(kind).short}). Check the settings and that ${target} is reachable from the internet.`;
}

export type HealthTone = 'ok' | 'err' | 'held' | 'off' | 'none';

export interface SinkHealth {
  tone: HealthTone;
  title: string;
  sub: string;
}

/** The card's health column: off, held after a 429, failing, delivered, or not yet. */
export function sinkHealth(s: Sink, open: readonly Issue[], now: number): SinkHealth {
  const st = s.status;
  if (!s.enabled) return { tone: 'off', title: 'Off', sub: 'receives nothing' };
  const held = toMs(st.held_until);
  if (held !== null && held > now) {
    return { tone: 'held', title: `Held until ${formatWhen(held, now, { today: false })}`, sub: `${sinkTypeInfo(s.type).label} asked to slow down (429)` };
  }
  const delivered = toMs(st.last_delivered_at);
  const failed = st.last_error ? toMs(st.last_error.at) : null;
  // The last error stays after a later success: it counts only while it is the newer of the two.
  if (st.last_error && failed !== null && (delivered === null || failed >= delivered)) {
    const k = st.last_error.kind;
    const fix = k === 'auth_failed' && s.type !== 'webhook' ? `replace the ${secretName(s.type)}` : outcomeInfo(k).permanent && !s.relay ? 'retrying hourly' : 'retrying';
    return { tone: 'err', title: `Failing · ${outcomeInfo(k).short}`, sub: `since ${formatWhen(failed, now)} · ${fix}` };
  }
  if (delivered !== null) {
    if (s.relay?.fallback) return { tone: 'ok', title: `Delivered ${formatAgo(delivered, now)}`, sub: 'gets what no route matches' };
    const n = sinkMessages(s, open).length;
    return { tone: 'ok', title: `Delivered ${formatAgo(delivered, now)}`, sub: n ? `${n} standing` : 'nothing standing' };
  }
  return { tone: 'none', title: 'No deliveries yet', sub: s.relay?.fallback ? 'gets what no route matches' : s.route_tags.length ? 'nothing on its tags yet' : 'gets every issue' };
}

/* ───────── Form and dialog texts ───────── */

/** The routing hint under the route tags: what the sink (or the draft) gets, and how much stands now. */
export function routingHint(s: Pick<Sink, 'route_tags' | 'min_severity'>, open: readonly Issue[], creating: boolean): string {
  const n = sinkMessages(s, open).length;
  const level = normalizeSeverity(s.min_severity);
  const at = level === 'critical' ? ' at critical' : level === 'warn' ? ' at warn or above' : '';
  const what = s.route_tags.length ? `Gets every issue tagged ${s.route_tags.join(' or ')}${at}.` : `No tag: gets every issue${at}, whatever its tags.`;
  return `${what} ${n} standing right now${creating && n ? ', posted when you create it' : ''}.`;
}

/** The route tags of `s` that no other enabled sink of the project gets, for the delete dialog. */
export function orphanedTags(s: Sink, all: readonly Sink[]): string[] {
  const others = all.filter((o) => o.id !== s.id && o.enabled);
  if (others.some((o) => o.route_tags.length === 0)) return [];
  return s.route_tags.filter((t) => !others.some((o) => o.route_tags.includes(t)));
}

/** Types whose target keeps posted messages after the sink is gone (nothing edits them any more). */
export function keepsMessages(type: string): boolean {
  return type === 'telegram';
}

/**
 * The form's banner for a saved sink that is failing or held, or null when it delivers (or is
 * off). Tone follows the card's health.
 */
export function statusBanner(s: Sink, open: readonly Issue[], now: number): { tone: 'crit' | 'warn'; icon: IconName; title: string; text: string } | null {
  const h = sinkHealth(s, open, now);
  if (h.tone === 'held') {
    return { tone: 'warn', icon: 'clock', title: h.title, text: `${sinkTypeInfo(s.type).label} asked ZeroAggro to slow down (429). Deliveries resume then; nothing is lost, the sink catches up with the standing set.` };
  }
  if (h.tone !== 'err' || !s.status.last_error) return null;
  const k = s.status.last_error.kind;
  const info = outcomeInfo(k);
  const text =
    k === 'auth_failed' && s.type !== 'webhook'
      ? `${sinkTarget(s)} refuses the ${secretName(s.type)}. Replace it below, save, then send a test.`
      : `${h.sub.charAt(0).toUpperCase()}${h.sub.slice(1)}. ${info.permanent ? 'ZeroAggro retries hourly until the settings change.' : 'ZeroAggro keeps retrying with backoff.'}`;
  return { tone: info.tone === 'warn' ? 'warn' : 'crit', icon: info.icon, title: h.title, text };
}

/** Route tags a form offers: every tag a sink or an open issue of the project names, plus `extra`. */
export function knownTags(sinks: readonly Sink[], open: readonly Issue[], extra: readonly string[] = []): string[] {
  return [...new Set([...sinks.flatMap((s) => s.route_tags), ...open.flatMap((i) => i.route_tags), ...extra])].sort();
}
