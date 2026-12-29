/**
 * Pure rules of the passkey screens (ADR 0016; approved mockup docs/mockups/zeroaggro-passkeys.html):
 * what a failed ceremony tells the user, the last-factor guard, labels and dates. A cancelled or
 * timed-out browser prompt is never an error (mockup: "Cancelled is not an error"), and a refused
 * sign-in says the same for every reason (ADR 0005).
 */
import { ApiError } from '../api/errors';
import type { Passkey } from '../api/types';
import { CeremonyError } from '../api/webauthn';
import { CookieNotKeptError } from '../state/session';
import { dayDiff, formatClock, formatDate, toMs } from './format';
import { COOKIE_NOT_KEPT_MESSAGE, describeRequestFailure, type RequestFailure } from './login';
import { MIN_PASSWORD_LEN } from './password';

/** The most runes a passkey label may have (auth.CheckPasskeyLabel). */
export const PASSKEY_LABEL_MAX = 64;

/** The placeholder of every passkey name field (mockup). */
export const PASSKEY_LABEL_PLACEHOLDER = 'e.g. MacBook Pro or YubiKey';

/** Why the last passkey of a passkey-only account cannot be revoked (mockup D, "Last passkey"). */
export const LAST_PASSKEY_GUARD = 'Add another passkey or set a password before removing your last passkey.';

/** Why the only password cannot be removed (mockup D, "Password-only"). */
export const ONLY_PASSWORD_GUARD = 'Your password is your only way to sign in. Add a passkey before you can remove it.';

/** What runs a passkey ceremony or a passkey change. */
export type PasskeyAction =
  | 'sign_in'
  | 'verify'
  | 'invite'
  | 'recover'
  | 'add'
  | 'rename'
  | 'revoke'
  | 'set_password'
  | 'remove_password';

/** A follow-up link the failure offers. */
export type PasskeyFailureLink = 'recover' | 'new_verify_link' | 'new_reset_link' | null;

/** A form field the server named; the view shows the message under it. */
export type PasskeyField = 'current_password' | 'new_password' | 'label';

export interface PasskeyFailure extends RequestFailure {
  /** `neutral`: the prompt was cancelled or timed out; shown calmly, nothing changed. */
  tone: 'neutral' | 'error';
  /** The emphasized first words (may be empty). */
  lead: string;
  link: PasskeyFailureLink;
  /** Set when the message belongs under this field. */
  field?: PasskeyField;
  /** The passkey is gone (404 on rename or revoke): the list behind it is out of date. */
  stale?: boolean;
}

const CANCELLED: Record<PasskeyAction, [lead: string, text: string]> = {
  sign_in: ['No passkey was used.', 'The prompt was cancelled or timed out. Try again, or sign in with your password.'],
  verify: ['No passkey was created.', 'The prompt was cancelled or timed out. Your link still works: try again.'],
  invite: ['No passkey was created.', 'The prompt was cancelled or timed out. Your invitation still works: try again, or use a password.'],
  recover: ['No passkey was created.', 'The prompt was cancelled or timed out. Nothing changed and your link still works: try again.'],
  add: ['No passkey was added.', 'The prompt was cancelled or timed out. Try again.'],
  rename: ['Nothing changed.', ''],
  revoke: ['Nothing changed.', ''],
  set_password: ['Nothing changed.', 'The passkey prompt was cancelled or timed out. Try again.'],
  remove_password: ['Nothing changed.', 'The passkey prompt was cancelled or timed out. Try again.'],
};

/** The browser cannot run passkeys (mockup A1 "Browser without passkeys"). */
export const PASSKEYS_UNSUPPORTED = 'This browser can’t use passkeys here. Open ZeroAggro in a current browser over HTTPS.';

/** A refused passkey sign-in: one message for every reason (ADR 0005). */
export const PASSKEY_NOT_ACCEPTED = 'That passkey wasn’t accepted.';

/** A possibly copied passkey (403, store.ErrPasskeyCloned). */
export const PASSKEY_CLONED =
  'This passkey may have been copied, so it was refused and marked in your passkey list. Use another way to sign in, then check your passkeys.';

/** A refused verification link (401). */
export const VERIFY_LINK_DEAD = 'This link no longer works. It may have expired or was already used: a link works once, for 24 hours.';

/** A refused recovery link (401). */
export const RECOVER_LINK_DEAD = 'This link no longer works. It may have expired, or it was already used. Recovery links work once, for one hour.';

const RATE_LIMITED: Record<PasskeyAction, string> = {
  sign_in: 'Too many sign-in attempts.',
  verify: 'Too many attempts.',
  invite: 'Too many attempts.',
  recover: 'Too many attempts.',
  add: 'Too many passkey changes.',
  rename: 'Too many passkey changes.',
  revoke: 'Too many passkey changes.',
  set_password: 'Too many attempts.',
  remove_password: 'Too many attempts.',
};

const CONFLICT: Record<PasskeyAction, string> = {
  sign_in: 'The sign-in couldn’t finish. Try again.',
  verify: 'This passkey is already enrolled. Use another device or security key.',
  // The invite screen turns its 409 into the "already have an account" notice (domain/invite.ts).
  invite: 'An account with this address already exists. Sign in instead.',
  recover: 'Your account has the most passkeys it may have. Tick “Revoke all existing passkeys”, or set a new password instead.',
  add: 'This passkey can’t be added: it is already enrolled, or your account has the most passkeys it may have. Revoke one first.',
  rename: 'The passkey couldn’t be renamed. Try again.',
  revoke: `This is your only way to sign in. ${LAST_PASSKEY_GUARD}`,
  set_password: 'Your account already has a password. Change it instead.',
  remove_password: ONLY_PASSWORD_GUARD,
};

const FORBIDDEN: Partial<Record<PasskeyAction, string>> = {
  recover: 'This address isn’t confirmed yet, so this server can’t recover it with a passkey. Set a new password instead.',
  remove_password: 'This server doesn’t allow removing the password yet.',
};

function fail(message: string, more: Partial<PasskeyFailure> = {}): PasskeyFailure {
  return { message, retryAt: null, tone: 'error', lead: '', link: null, ...more };
}

/** What a failed passkey ceremony or passkey change tells the user. */
export function describePasskeyError(err: unknown, action: PasskeyAction, now: number): PasskeyFailure {
  if (err instanceof CookieNotKeptError) return fail(COOKIE_NOT_KEPT_MESSAGE);
  if (err instanceof CeremonyError) {
    switch (err.kind) {
      case 'cancelled': {
        const [lead, text] = CANCELLED[action];
        return fail(text, { tone: 'neutral', lead });
      }
      case 'unsupported':
        return fail(PASSKEYS_UNSUPPORTED);
      case 'duplicate':
        return fail('This device or security key already holds a passkey for your account. Use another one.');
      case 'failed':
        return fail('The passkey prompt failed. Try again.');
    }
  }
  const res = describeRequestFailure(err, now, {
    failed: 'Something went wrong. Try again.',
    rateLimited: RATE_LIMITED[action],
    serverDown: (status) => `The server is busy right now (${status}). Try again in a moment.`,
  });
  if (!(res instanceof ApiError)) return fail(res.message, { retryAt: res.retryAt });
  switch (res.status) {
    case 401:
      if (action === 'sign_in') return fail(PASSKEY_NOT_ACCEPTED, { link: 'recover' });
      if (action === 'verify') return fail(VERIFY_LINK_DEAD, { link: 'new_verify_link' });
      if (action === 'recover') return fail(RECOVER_LINK_DEAD, { link: 'new_reset_link' });
      // Signed-in steps: useCeremony has checked /me, so the session is alive (a dead one shows
      // the sign-in view). The ceremony or its confirmation expired, or the confirming passkey
      // was revoked meanwhile.
      return fail('This confirmation expired or no longer works. Try again.');
    case 403:
      if (res.code === 'email_unverified') return fail('Confirm your email address first.');
      return fail(FORBIDDEN[action] ?? PASSKEY_CLONED);
    case 404:
      if (action === 'rename' || action === 'revoke') return fail('That passkey is gone. The list was refreshed.', { stale: true });
      return fail('Passkeys aren’t available on this server.');
    case 409:
      return fail(CONFLICT[action]);
    case 400:
      return badRequest(res, action);
  }
  return fail(`The request failed (${res.status}). Try again.`);
}

function badRequest(res: ApiError, action: PasskeyAction): PasskeyFailure {
  switch (res.field) {
    case 'current_password':
      return fail('Password not accepted.', { field: 'current_password' });
    case 'new_password':
      return fail(`This password isn’t accepted. Use at least ${MIN_PASSWORD_LEN} characters.`, { field: 'new_password' });
    case 'label':
      return fail(`Use a name of up to ${PASSKEY_LABEL_MAX} characters.`, { field: 'label' });
    case 'passkey':
      return fail('That passkey wasn’t accepted. Confirm with a passkey of this account.');
    case 'challenge_id':
    case 'response':
      return fail(action === 'sign_in' ? PASSKEY_NOT_ACCEPTED : 'The passkey prompt took too long or didn’t match. Try again.', {
        link: action === 'sign_in' ? 'recover' : null,
      });
  }
  return fail('Check your input and try again.');
}

/* ───────── Labels ───────── */

/** Why `label` is refused (null when fine). A blank label is fine unless `required` (rename). */
export function passkeyLabelProblem(label: string, required: boolean): string | null {
  const l = label.trim();
  if (!l) return required ? 'Enter a name.' : null;
  if ([...l].length > PASSKEY_LABEL_MAX) return `Use a name of up to ${PASSKEY_LABEL_MAX} characters.`;
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f-\u009f]/.test(l)) return 'Use a name without control characters.';
  return null;
}

/* ───────── Guards and modes ───────── */

/** The account's ways to sign in, as the Account page knows them. */
export interface AccountFactors {
  hasPassword: boolean;
  passkeyCount: number;
}

/** The last-factor guard on a passkey: it is the account's only way to sign in. */
export function isLastPasskey(f: AccountFactors): boolean {
  return !f.hasPassword && f.passkeyCount <= 1;
}

/**
 * The Password card's shape (mockup D): `none` (passkey-only: "Not set", add one), `hybrid`
 * (change, and remove when the server allows passkey-only accounts), `only` (the password is
 * the only way in: remove is shown disabled where removing exists at all).
 */
export type PasswordCardMode = 'none' | 'hybrid' | 'only';

export function passwordCardMode(f: AccountFactors): PasswordCardMode {
  if (!f.hasPassword) return 'none';
  return f.passkeyCount > 0 ? 'hybrid' : 'only';
}

/** How the user confirms a sensitive change: what the account has, password first when both. */
export type ConfirmMethod = 'password' | 'passkey';

export function confirmMethods(f: AccountFactors): ConfirmMethod[] {
  const out: ConfirmMethod[] = [];
  if (f.passkeyCount > 0) out.push('passkey');
  if (f.hasPassword) out.push('password');
  return out;
}

/* ───────── Dates ───────── */

/** "today", "3 Mar 2026". */
function day(ms: number, now: number): string {
  return dayDiff(ms, now) === 0 ? 'today' : formatDate(ms);
}

/** The row's metadata: "Added 3 Mar 2026 · Last used today, 09:12" (mockup D). */
export function passkeyMeta(p: Pick<Passkey, 'created_at' | 'last_used_at'>, now: number): string {
  const added = toMs(p.created_at);
  const used = toMs(p.last_used_at);
  const addedText = added === null ? '' : `Added ${day(added, now)}`;
  let usedText = 'Not used yet';
  if (used !== null) {
    const dd = dayDiff(used, now);
    usedText = dd === 0 ? `Last used today, ${formatClock(used)}` : dd === -1 ? `Last used yesterday, ${formatClock(used)}` : `Last used ${formatDate(used)}`;
  }
  return addedText ? `${addedText} · ${usedText}` : usedText;
}

/* ───────── Verification mode ───────── */

/** How a sign-up is confirmed: with the password chosen at sign-up, or by creating a passkey. */
export type VerifyMode = 'password' | 'passkey';

/** The mode a mailed link names (`mode=passkey`); anything else is the password mode. */
export function verifyModeOf(raw: unknown): VerifyMode {
  return raw === 'passkey' ? 'passkey' : 'password';
}

/** The mode a pasted link names, or null for a bare token (it names none). */
export function pastedVerifyMode(text: string): VerifyMode | null {
  const q = text.indexOf('?');
  if (q < 0) return null;
  const mode = new URLSearchParams(text.slice(q + 1).split('#')[0]).get('mode');
  return mode === null ? null : verifyModeOf(mode);
}
