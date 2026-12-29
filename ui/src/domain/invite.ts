/**
 * Pure rules of the invite-link sign-up (#244, ADR 0016 "Invite-token sign-up";
 * cloud/internal/api/invite_signup.go): where a refused step leaves the screen, and what a failed
 * request tells the user. The server's answers: one 400 invalid_request on `token` for every
 * malformed, unknown, expired, used or replaced token; 409 conflict when the invited address
 * already has a verified account; 404 (no passkeys) or 403 (passkey-only accounts off) on the
 * passkey steps; 429 and 503 with Retry-After.
 */
import { ApiError } from '../api/errors';
import { describeRequestFailure, type RequestFailure } from './login';
import { MIN_PASSWORD_LEN } from './password';

/** Where a refused step leaves the screen for good: no retry of this link can change it. */
export type InviteDeadEnd =
  /** The link can never sign up: the token is malformed, unknown, expired, used or replaced. */
  | 'invalid'
  /** The invited address has a verified account: its owner signs in instead. */
  | 'exists';

/** A failure the screen shows and the user can retry (after `retryAt`, if set). */
export interface InviteFailure extends RequestFailure {
  /** The message belongs under the password field. */
  field: 'password' | null;
}

/** The step that failed: the inspection on opening the link, or the password sign-up. */
export type InviteStep = 'inspect' | 'password';

/**
 * The dead end a refused sign-up step (passkey or password) reaches, or null for any other
 * failure. A 409 is taken as "the address has an account": the only other 409 of the passkey
 * finish is a credential ID that is already registered, which a brand-new passkey does not have.
 */
export function inviteDeadEnd(err: unknown): InviteDeadEnd | null {
  if (!(err instanceof ApiError)) return null;
  if (err.status === 400 && err.field === 'token') return 'invalid';
  if (err.status === 409) return 'exists';
  return null;
}

/**
 * The server refuses passkey sign-up as configured (404 without passkeys, 403 while passkey-only
 * accounts are off): the same link still signs up with a password.
 */
export function invitePasskeysRefused(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 403 || err.status === 404);
}

const RATE_LIMITED: Record<InviteStep, string> = {
  inspect: 'Too many invitation requests from this connection.',
  password: 'Too many attempts.',
};

const SERVER_DOWN: Record<InviteStep, (status: number) => string> = {
  inspect: (st) => `The server couldn’t check your invitation right now (${st}). Try again in a moment.`,
  password: (st) => `The server couldn’t create the account right now (${st}). Your invitation still works: try again.`,
};

/** What a failed inspection or password sign-up means: a dead end, or a failure to show. */
export function describeInviteError(err: unknown, step: InviteStep, now: number): InviteDeadEnd | InviteFailure {
  const end = inviteDeadEnd(err);
  if (end) return end;
  const fail = (message: string, more: Partial<InviteFailure> = {}): InviteFailure => ({ message, retryAt: null, field: null, ...more });
  const res = describeRequestFailure(err, now, {
    failed: 'Something went wrong. Try again.',
    rateLimited: RATE_LIMITED[step],
    serverDown: SERVER_DOWN[step],
  });
  if (!(res instanceof ApiError)) return fail(res.message, { retryAt: res.retryAt });
  if (res.status === 400) {
    // The token is the inspection's only input; the password sign-up's other one is the password.
    if (step === 'inspect') return 'invalid';
    return fail(`This password isn’t accepted. Use at least ${MIN_PASSWORD_LEN} characters.`, { field: 'password' });
  }
  return fail(`The request failed (${res.status}). Try again.`);
}
