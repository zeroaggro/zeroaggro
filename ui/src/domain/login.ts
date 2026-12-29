/** Pure rules of the login view: what a failed sign-in tells the user, and how long to wait. */
import type { LoginMethod } from '../api/auth';
import { ApiError } from '../api/errors';
import { CookieNotKeptError, type LoginNotice, type Welcome } from '../state/session';

/** Wait after a 429 whose Retry-After is missing or malformed (the relay limit is per minute). */
export const DEFAULT_RETRY_AFTER_SEC = 60;

/** What a sign-in (login or email verification) says when the browser dropped the cookie. */
export const COOKIE_NOT_KEPT_MESSAGE =
  'Signed in, but the browser did not keep the session cookie. Open the dashboard over HTTPS, or allow cookies for this site.';

/** What a failed form request tells the user, and how long its submit stays disabled. */
export interface RequestFailure {
  message: string;
  /** Epoch ms before which the form stays disabled (rate limit), if any. */
  retryAt: number | null;
}

export type LoginFailure = RequestFailure;

/** The per-form wording of the failures every form maps alike. */
export interface RequestFailureTexts {
  /** Anything that is not an ApiError. */
  failed: string;
  rateLimited: string;
  serverDown: (status: number) => string;
}

const NETWORK_FAILURE = 'Couldn’t reach the server. Check the connection and try again.';

/**
 * The failures every form (sign-in, forgot, reset and change password) maps the same way: a
 * non-ApiError, 429 (wait Retry-After, else DEFAULT_RETRY_AFTER_SEC), no network, and 5xx (wait
 * Retry-After when the server sent one). Any other status comes back as the ApiError itself, for
 * the form to map.
 */
export function describeRequestFailure(err: unknown, now: number, texts: RequestFailureTexts): RequestFailure | ApiError {
  if (!(err instanceof ApiError)) return { message: texts.failed, retryAt: null };
  if (err.status === 429) {
    const sec = err.retryAfterSec ?? DEFAULT_RETRY_AFTER_SEC;
    return { message: texts.rateLimited, retryAt: now + sec * 1000 };
  }
  if (err.isNetwork) return { message: NETWORK_FAILURE, retryAt: null };
  if (err.status >= 500) {
    const retryAt = err.retryAfterSec !== undefined ? now + err.retryAfterSec * 1000 : null;
    return { message: texts.serverDown(err.status), retryAt };
  }
  return err;
}

/**
 * A wrong credential gets the same message whatever was wrong (unknown email, wrong password,
 * wrong token), so the form never reveals whether an email has an account.
 */
export function describeLoginError(err: unknown, method: LoginMethod, now: number): LoginFailure {
  if (err instanceof CookieNotKeptError) return { message: COOKIE_NOT_KEPT_MESSAGE, retryAt: null };
  const res = describeRequestFailure(err, now, {
    failed: 'Sign-in failed. Try again.',
    rateLimited: 'Too many sign-in attempts.',
    serverDown: (status) => `The server couldn’t sign you in right now (${status}).`,
  });
  if (!(res instanceof ApiError)) return res;
  if (res.status === 401) {
    const what = method === 'admin_token' ? 'Admin token' : 'Email or password';
    return { message: `${what} not accepted.`, retryAt: null };
  }
  return { message: `Sign-in failed (${res.status}).`, retryAt: null };
}

/** Whole seconds left until `retryAt` (rounded up, never negative). */
export function secondsLeft(retryAt: number | null, now: number): number {
  return retryAt === null ? 0 : Math.max(0, Math.ceil((retryAt - now) / 1000));
}

/** A sign-in notice: `lead` is the emphasized first sentence (may be empty), `text` the rest. */
export interface LoginNoticeText {
  lead: string;
  text: string;
}

/** What the sign-in view says about why it shows (approved mockup A1); null for none. */
export function loginNoticeText(notice: LoginNotice): LoginNoticeText | null {
  switch (notice) {
    case 'expired':
      return { lead: '', text: 'Your session ended. Sign in again.' };
    case 'signed_out':
      return { lead: '', text: 'You are signed out.' };
    case 'password_reset':
      return { lead: 'Password changed.', text: 'You were signed out everywhere. Sign in with the new password.' };
    case 'account_deleted':
      return { lead: '', text: 'Your account was deleted. You are signed out.' };
    case 'passkey_revoked':
      return { lead: 'Passkey revoked.', text: 'This browser signed in with it, so it was signed out. Sign in another way.' };
    case null:
      return null;
  }
}

/** The dashboard's one-time confirmation after a sign-in (mockups A1, A3; recovery, ADR 0016). */
export function welcomeText(welcome: Welcome): string | null {
  switch (welcome) {
    case 'email_verified':
      return 'Email confirmed. You’re signed in.';
    case 'passkey_verified':
      return 'Email confirmed and passkey created. You’re signed in.';
    case 'invite_joined':
      return 'Account created. You’re signed in.';
    case 'invite_joined_passkey':
      return 'Account created with your passkey. You’re signed in.';
    case 'passkey_signed_in':
      return 'Signed in with your passkey.';
    case 'passkey_recovered':
      return 'Passkey created. Every other device was signed out.';
    case 'passkey_recovered_revoked':
      return 'Passkey created and older passkeys revoked. Every other device was signed out.';
    case null:
      return null;
  }
}
