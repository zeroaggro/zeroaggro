/** Pure account helpers for the Account page: profile, data export and account deletion. */
import { AccountDeletionConflict } from '../api/auth';
import { ApiError } from '../api/errors';
import { CeremonyError } from '../api/webauthn';
import type { Account, SharedProject } from '../api/types';
import { initials } from './format';
import { describeRequestFailure, type RequestFailure } from './login';

export interface MembershipCounts {
  /** Projects the user owns. */
  owner: number;
  /** Projects the user is an editor or viewer of. */
  member: number;
}

/** "Owner of N · member of M": owned projects vs every other role. */
export function membershipCounts(account: Pick<Account, 'memberships'>): MembershipCounts {
  const owner = account.memberships.filter((m) => m.role === 'owner').length;
  return { owner, member: account.memberships.length - owner };
}

/** Avatar initials from an email's local part ("sam.rivera@x" → "SR"). */
export function emailInitials(email: string): string {
  return initials((email.split('@')[0] ?? '').replace(/[._+-]+/g, ' '));
}

/* ───────── Data export (GET /api/v1/me/export) ───────── */

/** The export's name when the server sent none: the cloud's own pattern, UTC date. */
export function exportFallbackName(now: number): string {
  return `zeroaggro-export-${new Date(now).toISOString().slice(0, 10)}.json`;
}

/** A failed export: the line under the button, and until when the button stays disabled. */
export interface ExportFailure {
  kind: 'rate_limited' | 'failed';
  message: string;
  /** Epoch ms; only for `rate_limited` (the hourly budget is spent). */
  retryAt: number | null;
}

/**
 * Maps a failed export. 429 is the hourly budget: the countdown runs from Retry-After (else
 * DEFAULT_RETRY_AFTER_SEC). A 503 means every export slot was busy: try again shortly.
 */
export function describeExportError(err: unknown, now: number): ExportFailure {
  const res = describeRequestFailure(err, now, {
    failed: 'The export failed. Try again.',
    rateLimited: 'You can download your data again in',
    serverDown: (status) => `The export failed (${status}). Try again in a moment.`,
  });
  if (res instanceof ApiError) return { kind: 'failed', message: `The export failed (${res.status}). Try again.`, retryAt: null };
  if (err instanceof ApiError && err.status === 429) return { kind: 'rate_limited', message: res.message, retryAt: res.retryAt };
  // A 503's Retry-After is a few seconds (a slot frees up); the button stays usable.
  return { kind: 'failed', message: res.message, retryAt: null };
}

/* ───────── Account deletion (GET /api/v1/me/deletion, DELETE /api/v1/me) ───────── */

/**
 * Whether the typed confirmation is the account's email the way the server compares it
 * (store.NormalizeEmail: surrounding white space trimmed, lower-cased; the stored email is
 * already normalized).
 */
export function confirmEmailMatches(typed: string, accountEmail: string): boolean {
  const t = typed.trim().toLowerCase();
  return t !== '' && t === accountEmail.trim().toLowerCase();
}

/** The delete button: it names the shared projects it also deletes once the box is ticked. */
export function deleteButtonLabel(shared: readonly SharedProject[], alsoShared: boolean): string {
  if (!alsoShared || shared.length === 0) return 'Delete account';
  return shared.length === 1 ? `Delete account and ${shared[0]!.name}` : `Delete account and ${shared.length} shared projects`;
}

/** Everyone a shared project's deletion affects: the user plus its other members. */
export function sharedMemberCount(shared: readonly SharedProject[]): number {
  const others = new Set(shared.flatMap((p) => p.other_members));
  return others.size + 1;
}

/** "A", "A and B", "A, B and C". */
export function joinNames(names: readonly string[]): string {
  if (names.length <= 1) return names[0] ?? '';
  return `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`;
}

/** The preview was refused because the email is not confirmed yet (withVerified: 403). */
export function isEmailUnverified(err: unknown): boolean {
  return err instanceof ApiError && err.code === 'email_unverified';
}

export type DeleteField = 'confirm_email' | 'current_password';

export type DeleteFailure =
  | { kind: 'field'; field: DeleteField; message: string }
  /** 409: the shared projects are now these (possibly none), not the confirmed ones; the user must confirm again. */
  | { kind: 'conflict'; shared: SharedProject[] }
  /** The passkey prompt was cancelled or timed out: nothing was deleted (a calm note, not an error). */
  | { kind: 'cancelled'; message: string }
  /** Below the form; `retryAt` (epoch ms) keeps the button disabled until then. */
  | ({ kind: 'form' } & RequestFailure);

/** Maps a failed DELETE /api/v1/me to what the dialog shows. */
export function describeDeleteError(err: unknown, now: number): DeleteFailure {
  if (err instanceof AccountDeletionConflict) return { kind: 'conflict', shared: err.sharedProjects };
  if (err instanceof CeremonyError) {
    if (err.kind === 'cancelled') return { kind: 'cancelled', message: 'The passkey prompt was cancelled or timed out. Nothing was deleted.' };
    if (err.kind === 'unsupported') return { kind: 'form', message: 'This browser can’t use passkeys here. Confirm with your password, or use a current browser.', retryAt: null };
    return { kind: 'form', message: 'The passkey prompt failed. Nothing was deleted; try again.', retryAt: null };
  }
  const res = describeRequestFailure(err, now, {
    failed: 'Deleting the account failed. Try again.',
    rateLimited: 'Too many attempts.',
    serverDown: (status) => `The server couldn’t delete the account right now (${status}). Nothing was deleted; try again.`,
  });
  if (!(res instanceof ApiError)) return { kind: 'form', ...res };
  if (res.status === 401) return { kind: 'form', message: 'Your session ended. Sign in again.', retryAt: null };
  if (res.status === 400 && res.field === 'current_password') {
    return { kind: 'field', field: 'current_password', message: 'Password not accepted.' };
  }
  if (res.status === 400 && res.field === 'passkey') {
    return { kind: 'form', message: 'That passkey wasn’t accepted. Confirm with a passkey of this account.', retryAt: null };
  }
  if (res.status === 403 && res.code === 'forbidden') {
    return { kind: 'form', message: 'This passkey may have been copied, so it was refused. Confirm another way, then check your passkeys.', retryAt: null };
  }
  if (res.status === 409) return { kind: 'form', message: 'This account has no passkey to confirm with. Use your password.', retryAt: null };
  if (res.status === 400 && res.field === 'confirm_email') {
    return { kind: 'field', field: 'confirm_email', message: 'This isn’t your account’s email address.' };
  }
  if (res.code === 'email_unverified') return { kind: 'form', message: 'Confirm your email address first.', retryAt: null };
  return { kind: 'form', message: `Deleting the account failed (${res.status}). Nothing was deleted.`, retryAt: null };
}
