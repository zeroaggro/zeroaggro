/**
 * Pure rules of a cloud project's life (#249; approved mockup docs/mockups/zeroaggro-projects.html):
 * the name rule, plan and quota wording, what deleting a project removes, and what a failed
 * request tells the user. No Vue, no I/O.
 */
import { ApiError, changeOutcomeUnknown } from '../api/errors';
import { ProjectSharedConflict } from '../api/projects';
import type { Account, ProjectDeletionPreview, ProjectLimits } from '../api/types';
import type { IconName } from '../components/icons';
import { joinNames } from './account';
import { formatCount } from './format';
import { describeRequestFailure } from './login';
import { nameFault } from './names';
import { plural } from './project';

/* ───────── Names ───────── */

const NAME_RULE = 'Enter a name for the project (1 to 100 characters).';

/** Why the cloud would refuse `name` as a project name, or null. */
export function projectNameProblem(name: string): string | null {
  switch (nameFault(name)) {
    case 'empty':
    case 'too_long':
      return NAME_RULE;
    case 'control':
      return 'Remove control characters.';
    case null:
      return null;
  }
}

/** Whether the typed confirmation is the project's name the way the server compares it (trimmed). */
export function confirmNameMatches(typed: string, name: string): boolean {
  const t = typed.trim();
  return t !== '' && t === name.trim();
}

/* ───────── Plans and quotas ───────── */

const PLAN_NAMES: Record<string, string> = { free: 'Free', trial: 'Trial', hobby: 'Hobby', pro: 'Pro', team: 'Team' };

/** A plan tier as shown: "Trial". A tier this build doesn't know keeps its own word. */
export function planName(tier: string): string {
  return PLAN_NAMES[tier] ?? tier.charAt(0).toUpperCase() + tier.slice(1);
}

/** How many projects the account owns of how many its plan allows. */
export interface OwnedQuota {
  owned: number;
  max: number;
  /** The plan's label, or null when the server named none. */
  plan: string | null;
  full: boolean;
}

/** Null while the account loads and on a server from before project quotas. */
export function ownedQuota(account: Account | null | undefined): OwnedQuota | null {
  if (!account || account.owned_projects === undefined || account.max_owned_projects === undefined) return null;
  const owned = account.owned_projects;
  const max = account.max_owned_projects;
  return { owned, max, plan: account.account_tier ? planName(account.account_tier) : null, full: owned >= max };
}

/** "all 3 projects", or "4 of 3 projects" when a smaller plan left the account above its limit. */
export function ownedPhrase(q: OwnedQuota): string {
  if (q.owned > q.max) return `${q.owned} of ${plural(q.max, 'project', 'projects')}`;
  return q.max === 1 ? 'the 1 project' : `all ${q.max} projects`;
}

/** One quota of a project: "2 / 3 members". */
export interface QuotaMeter {
  id: 'agents' | 'members' | 'apps';
  label: string;
  /** Null while unknown (still loading, or this server doesn't tell). */
  used: number | null;
  max: number;
  /** 0–100, for the meter. */
  pct: number;
  full: boolean;
}

/** What a project uses now. `members` counts the pending invitations too, as the plan does. */
export interface ProjectUsage {
  agents: number | null;
  members: number | null;
  apps: number | null;
}

export function projectQuotas(limits: ProjectLimits, usage: ProjectUsage): QuotaMeter[] {
  const meter = (id: QuotaMeter['id'], label: string, used: number | null, max: number): QuotaMeter => ({
    id,
    label,
    used,
    max,
    pct: used === null ? 0 : max === 0 ? 100 : Math.min(100, Math.round((used / max) * 100)),
    full: used !== null && used >= max,
  });
  return [
    meter('agents', 'Agents', usage.agents, limits.max_agents),
    meter('members', 'Members', usage.members, limits.max_members),
    meter('apps', 'Analytics apps', usage.apps, limits.max_analytics_apps),
  ];
}

/** "At the Trial limit: Agents and Members.", or null below every limit. */
export function quotaLimitNote(meters: readonly QuotaMeter[], tier: string): string | null {
  const full = meters.filter((m) => m.full).map((m) => m.label);
  if (!full.length) return null;
  return `At the ${planName(tier)} limit: ${joinNames(full)}.`;
}

/** "2 members and 1 invitation". */
export function seatsLine(members: number, pending: number): string {
  return `${plural(members, 'member', 'members')} and ${plural(pending, 'invitation', 'invitations')}`;
}

/** Why nobody else can be invited now, or null while the plan has a free seat. */
export function seatsFullText(taken: number, max: number, tier: string): string | null {
  if (taken < max) return null;
  if (max <= 1) return `The ${planName(tier)} plan has no seats for other members.`;
  return `All ${max} seats of the ${planName(tier)} plan are taken. Remove a member or revoke an invitation to invite someone else.`;
}

/** How long single events and the daily totals are kept: "30 days" (emphasized), "365 days". */
export function retentionParts(limits: ProjectLimits): { raw: string; rollups: string } {
  return { raw: plural(limits.analytics_retention_days, 'day', 'days'), rollups: plural(limits.analytics_rollup_retention_days, 'day', 'days') };
}

/** The Apps & Keys footer: "1 of 3 apps · 100,000 events/day per app · 30d analytics retention". */
export function analyticsPlanLine(apps: number, limits: ProjectLimits): string {
  return [
    `${apps} of ${plural(limits.max_analytics_apps, 'app', 'apps')}`,
    `${formatCount(limits.analytics_daily_events)} events/day per app`,
    `${limits.analytics_retention_days}d analytics retention`,
  ].join(' · ');
}

/* ───────── Deleting ───────── */

export interface DeletionRow {
  id: 'agents' | 'sources' | 'sinks' | 'apps' | 'invitations' | 'empty';
  icon: IconName;
  /** "2 agents": the emphasized part. */
  what: string;
  detail: string;
  outcome: 'deleted' | 'cancelled';
}

/** What goes with the project: only what it has, or one line for an empty project. */
export function deletionRows(p: ProjectDeletionPreview): DeletionRow[] {
  const rows: (DeletionRow | null)[] = [
    p.agents ? { id: 'agents', icon: 'server', what: plural(p.agents, 'agent', 'agents'), detail: 'with metrics and ingest tokens', outcome: 'deleted' } : null,
    p.sources ? { id: 'sources', icon: 'sources', what: plural(p.sources, 'source', 'sources'), detail: 'with their issues and history', outcome: 'deleted' } : null,
    p.sinks
      ? {
          id: 'sinks',
          icon: 'send',
          what: plural(p.sinks, 'sink', 'sinks'),
          detail: 'any posted Telegram messages are removed',
          outcome: 'deleted',
        }
      : null,
    p.analytics_apps
      ? { id: 'apps', icon: 'analytics', what: plural(p.analytics_apps, 'analytics app', 'analytics apps'), detail: 'all events and sessions', outcome: 'deleted' }
      : null,
    p.pending_invitations
      ? { id: 'invitations', icon: 'mail', what: plural(p.pending_invitations, 'pending invitation', 'pending invitations'), detail: '', outcome: 'cancelled' }
      : null,
  ];
  const known = rows.filter((r): r is DeletionRow => r !== null);
  if (known.some((r) => r.outcome === 'deleted')) return known;
  return [{ id: 'empty', icon: 'grid', what: 'The empty project', detail: 'nothing is connected to it', outcome: 'deleted' }, ...known];
}

/** "both members" / "all 3 members": everyone who loses the project, the user included. */
export function everyMember(otherMembers: readonly string[]): string {
  const n = otherMembers.length + 1;
  return n === 2 ? 'both members' : `all ${n} members`;
}

/** Whether both lists name the same people, in any order. */
export function sameMembers(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && [...a].sort().join('\n') === [...b].sort().join('\n');
}

/* ───────── Failed requests ───────── */

export type ProjectAction = 'create' | 'rename' | 'preview' | 'delete';

export interface ProjectFailure {
  kind: 'other' | 'plan_limit' | 'unverified' | 'gone' | 'forbidden' | 'conflict';
  /** The field the message belongs under, or null for a line below the form. */
  field: 'name' | 'confirm_name' | null;
  /** The emphasized first sentence (may be empty). */
  lead: string;
  text: string;
  /** Epoch ms before which the form stays disabled (rate limit), if any. */
  retryAt: number | null;
  /** What the dashboard shows may be out of date now: refetch. */
  stale: boolean;
  /** 409 on delete: the members who use the project too. */
  otherMembers: readonly string[];
}

const RATE_LIMITED: Record<ProjectAction, { lead: string; text: string }> = {
  create: { lead: 'Nothing was created.', text: 'Too many new projects in a short time.' },
  rename: { lead: 'The name wasn’t saved.', text: 'Too many requests right now.' },
  preview: { lead: '', text: 'Too many requests right now.' },
  delete: { lead: 'Nothing was deleted.', text: 'Too many requests right now.' },
};

/** The request may have worked although its answer never arrived or couldn't be read. */
const UNCLEAR: Record<Exclude<ProjectAction, 'preview'>, { lead: string; text: string }> = {
  create: { lead: 'It’s unclear whether the project was created.', text: 'The server’s answer got lost. Look in the project switcher before you try again.' },
  rename: { lead: '', text: 'Couldn’t confirm that the name was saved. Check your connection and try again.' },
  delete: { lead: 'It’s unclear whether the project was deleted.', text: 'The server’s answer got lost. Look in the project switcher before you try again.' },
};

const FAILED: Record<ProjectAction, string> = {
  create: 'Creating the project failed',
  rename: 'Saving the name failed',
  preview: 'Couldn’t load what would be deleted',
  delete: 'Deleting the project failed',
};

/** What a failed project request tells the user. */
export function describeProjectError(err: unknown, action: ProjectAction, now: number): ProjectFailure {
  const fail = (text: string, more: Partial<ProjectFailure> = {}): ProjectFailure => ({
    kind: 'other', field: null, lead: '', text, retryAt: null, stale: false, otherMembers: [], ...more,
  });
  if (err instanceof ProjectSharedConflict) {
    return fail('Other people use this project too.', { kind: 'conflict', stale: true, otherMembers: err.otherMembers });
  }
  const res = describeRequestFailure(err, now, {
    failed: `${FAILED[action]}. Try again.`,
    rateLimited: RATE_LIMITED[action].text,
    serverDown: (status) => `${FAILED[action]} (${status}). Try again in a moment.`,
  });
  if (action !== 'preview' && changeOutcomeUnknown(err)) {
    return fail(UNCLEAR[action].text, { lead: UNCLEAR[action].lead, retryAt: res instanceof ApiError ? null : res.retryAt, stale: true });
  }
  if (!(res instanceof ApiError)) {
    const limited = err instanceof ApiError && err.status === 429;
    return fail(res.message, { lead: limited ? RATE_LIMITED[action].lead : '', retryAt: res.retryAt });
  }
  if (res.status === 401) return fail('Your session ended. Sign in again.');
  switch (res.code) {
    case 'plan_limit_exceeded':
      return fail('You own as many projects as your plan allows. Delete one you no longer use, or move to a larger plan.', {
        kind: 'plan_limit',
        lead: 'Project limit reached.',
        stale: true,
      });
    case 'email_unverified':
      return fail(
        action === 'create'
          ? 'Confirm your email address first: open the link in the mail we sent you, then try again.'
          : 'Confirm your email address first: open the link in the mail we sent you, then come back here.',
        { kind: 'unverified' },
      );
    case 'invalid_request':
      if (res.field === 'name') return fail(NAME_RULE, { field: 'name' });
      // The name was compared with the project's current one: someone renamed it meanwhile.
      if (res.field === 'confirm_name') return fail('This isn’t the project’s current name.', { field: 'confirm_name', stale: true });
      break;
    case 'forbidden':
      return fail(
        action === 'create' ? 'Your account isn’t allowed to create projects.' : 'You are no longer an owner of this project. Only owners can rename or delete it.',
        { kind: 'forbidden', stale: true },
      );
    case 'not_found':
      return fail('This project no longer exists, or you are no longer a member.', { kind: 'gone', stale: true });
  }
  return fail(`${FAILED[action]} (${res.status}).`);
}
