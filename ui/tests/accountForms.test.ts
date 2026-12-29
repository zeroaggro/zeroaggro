import { describe, expect, it } from 'vitest';
import { ApiError } from '../src/api/errors';
import {
  describeAccountError,
  findVerifyToken,
  maskToken,
  VERIFY_REFUSED,
} from '../src/domain/accountForms';
import { CookieNotKeptError } from '../src/state/session';

const NOW = Date.UTC(2026, 11, 12, 12, 0, 0);
const TOKEN = `za_v_${'A'.repeat(39)}3f9a`;

describe('findVerifyToken', () => {
  it('takes the token alone, padded, or out of the pasted mail link', () => {
    expect(findVerifyToken(TOKEN)).toBe(TOKEN);
    expect(findVerifyToken(`  ${TOKEN}\n`)).toBe(TOKEN);
    expect(findVerifyToken(`https://app.example.com/#/verify?token=${TOKEN}`)).toBe(TOKEN);
  });

  it('refuses anything else', () => {
    expect(findVerifyToken(undefined)).toBeNull();
    expect(findVerifyToken(['x'])).toBeNull();
    expect(findVerifyToken('')).toBeNull();
    expect(findVerifyToken(TOKEN.slice(0, -1))).toBeNull();
    expect(findVerifyToken(`${TOKEN}x`)).toBeNull();
    expect(findVerifyToken(`x${TOKEN}`)).toBeNull();
    expect(findVerifyToken(TOKEN.replace('za_v_', 'za_r_'))).toBeNull();
  });

  it('masks all but the last four characters', () => {
    expect(maskToken(TOKEN)).toBe('za_v_••••3f9a');
  });
});

describe('describeAccountError (mockup A2–A4)', () => {
  const api = (status: number, code = 'internal_error', retryAfterSec?: number) =>
    new ApiError(status, '/x', 'm', code as ApiError['code'], undefined, retryAfterSec);

  it('rate limits name the action and keep the Retry-After', () => {
    expect(describeAccountError(api(429, 'rate_limited', 2280), 'register', NOW)).toMatchObject({
      message: 'Too many sign-ups from this connection.',
      retryAt: NOW + 2_280_000,
    });
    expect(describeAccountError(api(429, 'rate_limited', 52), 'verify', NOW).message).toBe('Too many attempts.');
    expect(describeAccountError(api(429, 'rate_limited'), 'resend', NOW)).toMatchObject({
      message: 'Too many requests from this connection.',
      retryAt: NOW + 60_000,
    });
  });

  it('every refused verification reads the same and offers a new link', () => {
    expect(describeAccountError(api(401, 'unauthorized'), 'verify', NOW)).toEqual({
      message: VERIFY_REFUSED,
      retryAt: null,
      offerNewLink: true,
    });
  });

  it('server, network, input and cookie failures', () => {
    expect(describeAccountError(api(503, 'unavailable', 5), 'register', NOW)).toMatchObject({
      message: 'The server couldn’t create the account right now (503). Try again in a moment.',
      retryAt: NOW + 5000,
    });
    expect(describeAccountError(api(503, 'unavailable'), 'verify', NOW).message).toBe(
      'The server couldn’t confirm the address right now (503). Your link still works; try again.',
    );
    expect(describeAccountError(api(0), 'resend', NOW).message).toBe('Couldn’t reach the server. Check the connection and try again.');
    expect(describeAccountError(api(400, 'invalid_request'), 'register', NOW).message).toBe('Check the email address.');
    const badPassword = new ApiError(400, '/x', 'm', 'invalid_request', 'password');
    expect(describeAccountError(badPassword, 'register', NOW).message).toBe('This password isn’t accepted. Use at least 10 characters.');
    expect(describeAccountError(new CookieNotKeptError(), 'verify', NOW).message).toContain('did not keep the session cookie');
    expect(describeAccountError(new Error('x'), 'verify', NOW).message).toBe('Something went wrong. Try again.');
  });
});
