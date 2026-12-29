/**
 * Pure rules of the cloud's logged-out account forms (ADR 0005; approved mockup
 * docs/mockups/zeroaggro-account.html, section a): the verification token and what a failed
 * request tells the user (the password policy is domain/password.ts). Messages never reveal
 * whether an email has an account.
 */
import { ApiError } from '../api/errors';
import { MIN_PASSWORD_LEN } from './password';
import { CookieNotKeptError } from '../state/session';
import { COOKIE_NOT_KEPT_MESSAGE, describeRequestFailure, type RequestFailure } from './login';

/** A verification token as the cloud mails it: `za_v_` and 43 base64url characters. */
const VERIFY_TOKEN = /(?:^|[^A-Za-z0-9_-])(za_v_[A-Za-z0-9_-]{43})(?![A-Za-z0-9_-])/;

/**
 * The verification token in `text`: the token itself, or the mail's whole link pasted in. Null
 * when there is none, so a mangled `?token=` falls back to the paste field.
 */
export function findVerifyToken(text: unknown): string | null {
  if (typeof text !== 'string') return null;
  return VERIFY_TOKEN.exec(text.trim())?.[1] ?? null;
}

/**
 * An invite token as the cloud mails it (#244, cloud/internal/auth/invite_signup.go): `za_i_` and
 * 32 random bytes in unpadded base64url, 43 characters. The cloud decodes strictly, so the last
 * character carries 4 data bits and 2 zero bits: one of the 16 characters below.
 */
const INVITE_TOKEN = /^za_i_[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$/;

/**
 * The invite token of an invitation link's `?invite=` value, or null when it is missing, repeated
 * or malformed: such a link can never sign up, so the sign-up view says so without asking the
 * server. Only the server knows whether a well-formed token is live.
 */
export function findInviteToken(raw: unknown): string | null {
  return typeof raw === 'string' && INVITE_TOKEN.test(raw) ? raw : null;
}

/** The token as the form shows it: its prefix (`za_v_`, `za_r_`) and the last four characters. */
export function maskToken(token: string): string {
  const prefix = /^za_[a-z]_/.exec(token)?.[0] ?? '';
  return `${prefix}••••${token.slice(-4)}`;
}

export type AccountAction = 'register' | 'verify' | 'resend';

export interface AccountFailure extends RequestFailure {
  /** Verify only: the token, email or password was refused; offer a new link. */
  offerNewLink: boolean;
}

const RATE_LIMITED: Record<AccountAction, string> = {
  register: 'Too many sign-ups from this connection.',
  verify: 'Too many attempts.',
  resend: 'Too many requests from this connection.',
};

const SERVER_FAILED: Record<AccountAction, (status: number) => string> = {
  register: (st) => `The server couldn’t create the account right now (${st}). Try again in a moment.`,
  verify: (st) => `The server couldn’t confirm the address right now (${st}). Your link still works; try again.`,
  resend: (st) => `The server couldn’t send the mail right now (${st}). Try again in a moment.`,
};

/** The one answer to every refused verification (ADR 0005: one identical 401). */
export const VERIFY_REFUSED =
  'That didn’t work. Check the email and the password you chose at sign-up. A link works once, for 24 hours.';

/** What a failed register, verify-email or resend request tells the user. */
export function describeAccountError(err: unknown, action: AccountAction, now: number): AccountFailure {
  const fail = (message: string, more: Partial<AccountFailure> = {}): AccountFailure => ({
    message,
    retryAt: null,
    offerNewLink: false,
    ...more,
  });
  if (err instanceof CookieNotKeptError) return fail(COOKIE_NOT_KEPT_MESSAGE);
  const res = describeRequestFailure(err, now, {
    failed: 'Something went wrong. Try again.',
    rateLimited: RATE_LIMITED[action],
    serverDown: SERVER_FAILED[action],
  });
  if (!(res instanceof ApiError)) return fail(res.message, { retryAt: res.retryAt });
  if (action === 'verify' && res.status === 401) return fail(VERIFY_REFUSED, { offerNewLink: true });
  if (res.code === 'invalid_request') {
    if (action === 'verify') return fail('Check the token, the email and the password.');
    if (action === 'register' && res.field === 'password') return fail(`This password isn’t accepted. Use at least ${MIN_PASSWORD_LEN} characters.`);
    return fail('Check the email address.');
  }
  return fail(`The request failed (${res.status}). Try again.`);
}
