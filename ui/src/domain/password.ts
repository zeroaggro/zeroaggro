/**
 * Pure rules of the password screens (#81): forgot password (C1), set a new password from the
 * mailed link (C2) and change password while signed in (C3). What a failed request tells the
 * user, how long to wait and the new-password policy.
 */
import { ApiError } from '../api/errors';
import { describeRequestFailure } from './login';

/** The cloud's policy (cloud/internal/auth MinPasswordLen, MaxPasswordBytes); it checks again. */
export const MIN_PASSWORD_LEN = 10;
export const MAX_PASSWORD_BYTES = 1024;

export const PASSWORD_HELP = `At least ${MIN_PASSWORD_LEN} characters.`;
const TOO_SHORT = `Use at least ${MIN_PASSWORD_LEN} characters.`;

/**
 * Why a new password is refused before it is sent, or null when it passes. Length counts
 * characters (code points) as the server does, not UTF-16 units.
 */
export function newPasswordProblem(password: string): string | null {
  if ([...password].length < MIN_PASSWORD_LEN) return TOO_SHORT;
  if (new TextEncoder().encode(password).length > MAX_PASSWORD_BYTES) return 'This password is too long.';
  return null;
}

/**
 * The way back from the forgot and reset screens: `/` is the sign-in view, or the dashboard for a
 * browser that is still signed in (both routes also render then).
 */
export function backLabel(signedIn: boolean): string {
  return signedIn ? 'Back to the dashboard' : 'Back to sign in';
}

export type PasswordScreen = 'forgot' | 'reset' | 'change';

/** The form field a failure belongs to; the message then shows under that field. */
export type PasswordField = 'email' | 'current_password' | 'new_password';

export type PasswordFailure =
  /** Shows under one field; the rest of the form is fine. */
  | { kind: 'field'; field: PasswordField; message: string }
  /** Reset only: every refused token (unknown, expired, used) is this one screen. */
  | { kind: 'invalid_link' }
  /** Shows below the form; `retryAt` (epoch ms) keeps the submit disabled until then. */
  | { kind: 'form'; message: string; retryAt: number | null };

function serverDown(screen: PasswordScreen, status: number): string {
  switch (screen) {
    case 'forgot':
      return `The server couldn’t send the link right now (${status}). Try again.`;
    case 'reset':
      return `The server couldn’t save the password right now (${status}). Your link still works; try again.`;
    case 'change':
      return `The server couldn’t change the password right now (${status}). Nothing changed; try again.`;
  }
}

/**
 * Maps a failed forgot / reset / change request to what the screen shows. The forgot screen
 * never learns whether an email has an account: the server answers 202 for every address.
 */
export function describePasswordError(screen: PasswordScreen, err: unknown, now: number): PasswordFailure {
  const failed = screen === 'forgot' ? 'Sending the link failed' : 'Changing the password failed';
  const res = describeRequestFailure(err, now, {
    failed: `${failed}. Try again.`,
    rateLimited: screen === 'forgot' ? 'Too many requests.' : 'Too many attempts.',
    serverDown: (status) => serverDown(screen, status),
  });
  if (!(res instanceof ApiError)) return { kind: 'form', ...res };
  if (screen === 'reset' && res.status === 401) return { kind: 'invalid_link' };
  if (screen === 'change' && res.status === 401) return { kind: 'form', message: 'Your session ended. Sign in again.', retryAt: null };
  if (res.status === 400 && res.code === 'invalid_request') {
    if (screen === 'forgot') return { kind: 'field', field: 'email', message: 'Enter a valid email address.' };
    if (res.field === 'current_password') return { kind: 'field', field: 'current_password', message: 'Current password not accepted.' };
    // The only other 400 of reset and change is the new-password policy.
    return { kind: 'field', field: 'new_password', message: `This password isn’t accepted. ${TOO_SHORT}` };
  }
  return { kind: 'form', message: `${failed} (${res.status}).`, retryAt: null };
}

/** A countdown in the unit the screens show: seconds, or whole minutes once it is over 90 s. */
export function waitParts(seconds: number): { n: number; unit: 's' | 'min' } {
  return seconds > 90 ? { n: Math.ceil(seconds / 60), unit: 'min' } : { n: seconds, unit: 's' };
}

