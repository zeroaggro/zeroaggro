/**
 * Pure rules of the cloud's members card and invitation strip (ADR 0005 "Invitations"; approved
 * mockup docs/mockups/zeroaggro-account.html, section b): what a failed team request tells the
 * user, and the labels of pending and received invitations.
 */
import { ApiError } from '../api/errors';
import type { IsoTime, PendingInvitation, TeamMember } from '../api/types';
import { dayDiff, formatDayMonth, toMs } from './format';
import { describeRequestFailure } from './login';

/** Owner actions on Team & Settings, and the invitee's answers on Overview. */
export type TeamAction = 'invite' | 'role' | 'remove' | 'revoke' | 'accept' | 'decline';

/** What a failed team request says: `lead` is the emphasized first sentence (may be empty). */
export interface TeamFailure {
  lead: string;
  text: string;
  /** Epoch ms before which the form stays disabled (rate limit), if any. */
  retryAt: number | null;
  /**
   * The invitation is no longer pending (404 on accept, decline or revoke). Every reason (expired,
   * revoked, used, someone else's) is the same 404, so the strip shows one neutral note.
   */
  gone: boolean;
}

/** What the failure of `action` is about, for the texts that name it. */
export interface TeamFailureContext {
  /** The project the owner action was on. */
  projectName?: string;
  /** Invite: the address as typed. */
  email?: string;
  /** Invite: the project's current members, to tell "already a member" from the 100-pending cap. */
  members?: readonly TeamMember[];
}

export const NO_LONGER_OWNER =
  'You are no longer an owner of this project, or the server couldn’t save the change. Reload to see the current members.';
export const INVITATION_GONE_LEAD = 'This invitation is no longer available.';
export const INVITATION_GONE_TEXT = 'It may have expired, been revoked or already been used. Ask the project’s owner for a new one.';
export const INVITE_CAP = 'This project has 100 pending invitations. Revoke some before you invite more.';
export const INVALID_EMAIL = 'Enter a valid email address.';
/** Lead of an invite the project's plan refuses (403 plan_limit_exceeded); the server says which limit. */
export const PLAN_LIMIT_LEAD = 'Member limit reached.';
/** Fallback when a plan-limit answer carries no message. */
export const PLAN_LIMIT_TEXT = 'The project’s plan allows no more members. Upgrade the plan to invite more.';

const OWNER_ACTIONS: ReadonlySet<TeamAction> = new Set(['invite', 'role', 'remove', 'revoke']);

/** An address as the server compares it: trimmed and lower-cased. */
export function normalizeEmail(email: string): string {
  return email.trim().toLowerCase();
}

/** Whether `email` is the address of one of `members`. */
export function isMemberAddress(email: string, members: readonly TeamMember[]): boolean {
  const e = normalizeEmail(email);
  return members.some((m) => normalizeEmail(m.email) === e);
}

/** A plausible address for the invite form (the server checks it for real). */
export function looksLikeEmail(email: string): boolean {
  return /^[^\s@]+@[^\s@]+$/.test(email.trim());
}

function serverDown(action: TeamAction, status: number): string {
  if (action === 'accept' || action === 'decline') return `Couldn’t ${action} the invitation (${status}). Nothing changed; try again.`;
  return `The server couldn’t save the change (${status}). Nothing changed; try again.`;
}

/** What a failed members or invitations request tells the user. */
export function describeTeamError(err: unknown, action: TeamAction, now: number, ctx: TeamFailureContext = {}): TeamFailure {
  const fail = (text: string, more: Partial<TeamFailure> = {}): TeamFailure => ({ lead: '', text, retryAt: null, gone: false, ...more });
  const res = describeRequestFailure(err, now, {
    failed: 'Something went wrong. Try again.',
    rateLimited: action === 'invite' ? 'Too many invitations right now.' : 'Too many requests right now.',
    serverDown: (status) => serverDown(action, status),
  });
  if (!(res instanceof ApiError)) return fail(res.message, { retryAt: res.retryAt });

  const project = ctx.projectName || 'This project';
  // The plan's member cap (#131): the server's message names the limit and how to lift it.
  if (res.code === 'plan_limit_exceeded' && action === 'invite') {
    return fail(res.message.trim() || PLAN_LIMIT_TEXT, { lead: PLAN_LIMIT_LEAD });
  }
  if (res.status === 403 && OWNER_ACTIONS.has(action)) return fail(NO_LONGER_OWNER);
  if (res.status === 404) {
    if (action === 'accept' || action === 'decline' || action === 'revoke') {
      return fail(INVITATION_GONE_TEXT, { lead: INVITATION_GONE_LEAD, gone: true });
    }
    if (action === 'role' || action === 'remove') return fail('This member is no longer in the project. Reload to see the current members.');
  }
  if (res.status === 409) {
    if (action === 'invite') {
      const email = ctx.email?.trim() ?? '';
      return email && isMemberAddress(email, ctx.members ?? []) ? fail(`${email} is already a member of this project.`) : fail(INVITE_CAP);
    }
    if (action === 'role') {
      return fail('Make another member owner before you change your own role.', { lead: `${project} needs at least one owner.` });
    }
    if (action === 'remove') {
      return fail('Make another member owner before you remove this one.', { lead: `${project} needs at least one owner.` });
    }
  }
  if (res.status === 400 && action === 'invite') return fail(INVALID_EMAIL);
  return fail(`The request failed (${res.status}). Try again.`);
}

/** A failure as one line (tests, aria). */
export function failureText(f: Pick<TeamFailure, 'lead' | 'text'>): string {
  return f.lead ? `${f.lead} ${f.text}` : f.text;
}

/** Under ~48 hours left: the expiry shows in amber. */
const SOON_MS = 48 * 60 * 60 * 1000;

export interface ExpiryLabel {
  /** "expires today", "expires tomorrow", "expires 17 Dec" or "expired". */
  text: string;
  soon: boolean;
}

/** When an invitation runs out, in local calendar terms. */
export function expiryLabel(expiresAt: IsoTime, now: number): ExpiryLabel {
  const ms = toMs(expiresAt);
  if (ms === null) return { text: 'expiry unknown', soon: false };
  if (ms <= now) return { text: 'expired', soon: true };
  const soon = ms - now < SOON_MS;
  const dd = dayDiff(ms, now);
  if (dd === 0) return { text: 'expires today', soon };
  if (dd === 1) return { text: 'expires tomorrow', soon };
  return { text: `expires ${formatDayMonth(ms)}`, soon };
}

/**
 * Who sent a pending invitation: "you" for the signed-in user, else the member's address while
 * they are a member, else null (the inviter left or their account is gone: say nothing).
 */
export function invitedByLabel(inv: Pick<PendingInvitation, 'invited_by'>, meId: string | null, members: readonly TeamMember[]): string | null {
  if (!inv.invited_by) return null;
  if (meId && inv.invited_by === meId) return 'you';
  return members.find((m) => m.user_id === inv.invited_by)?.email ?? null;
}

/** "Invited by you · expires tomorrow"; the expiry alone when the inviter is unknown. */
export function pendingInvitationLine(
  inv: Pick<PendingInvitation, 'invited_by' | 'expires_at'>,
  meId: string | null,
  members: readonly TeamMember[],
  now: number,
): ExpiryLabel {
  const exp = expiryLabel(inv.expires_at, now);
  const by = invitedByLabel(inv, meId, members);
  if (by) return { text: `Invited by ${by} · ${exp.text}`, soon: exp.soon };
  return { text: exp.text.charAt(0).toUpperCase() + exp.text.slice(1), soon: exp.soon };
}

const COUNT_WORDS = ['', 'One invitation', 'Two invitations'];

/** "One invitation for sam@example.com", "Two invitations for …", "3 invitations for …". */
export function stripHeading(pending: number, email: string | null): string {
  if (pending <= 0) return 'Invitations';
  const what = COUNT_WORDS[pending] ?? `${pending} invitations`;
  return email ? `${what} for ${email}` : what;
}

/** The switcher badge's accessible label. */
export function pendingInvitationsLabel(n: number): string {
  return n === 1 ? '1 pending invitation' : `${n} pending invitations`;
}
