/**
 * The cloud's passkey API (ADR 0016, cloud/internal/api/passkey.go), one deep module: each
 * method runs a whole ceremony (begin → browser prompt → finish) and returns what the view needs.
 * Callers never see challenge IDs or options; a passkey proof only travels from `confirm()` into
 * the request it confirms.
 *
 * Failures: an ApiError for every server answer (the begin or the finish), a CeremonyError
 * (./webauthn.ts) for the browser step. Signed-in calls are plain calls, like AuthClient's: the
 * views run them through useSessionCall, which reports a 401 to the session.
 */
import { endpoints } from './endpoints';
import { ApiError } from './errors';
import { createCaller, parsedBody, type HttpClientOptions } from './http';
import { mapPasskey } from './map';
import type { Passkey } from './types';
import { CeremonyError, NO_WEBAUTHN, type CredentialJSON, type WebAuthnBrowser } from './webauthn';
import {
  isWireCreationBegin,
  isWireDeletePasskeyResponse,
  isWirePasskeyResponse,
  isWirePasskeysResponse,
  isWireRequestBegin,
  type WirePasskeyProof,
} from './wire';

/** A finished passkey re-authentication: the proof of one sensitive change, used once. */
export interface PasskeyProof {
  challengeId: string;
  response: CredentialJSON;
}

/** How the user confirms adding a passkey: the current password, or a passkey they have. */
export type AddPasskeyFactor = { kind: 'password'; password: string } | { kind: 'passkey' };

export interface RecoverOptions {
  /** Revoke every passkey enrolled before (a lost or stolen authenticator). */
  revokeExisting: boolean;
  /** Optional; blank lets the server name it. */
  label: string;
}

export interface PasskeyClient {
  /** Whether this browser can run a passkey prompt here. */
  supported(): boolean;
  /**
   * Discoverable sign-in (no email). Resolves once the server set the session cookie. 401 for a
   * refused passkey (one answer for every reason), 403 for a possibly cloned one, 503 busy, 429.
   */
  signIn(signal?: AbortSignal): Promise<void>;
  /**
   * The first passkey of a passkey sign-up, with the mailed verification token: confirms the
   * address and signs in (session cookie). Every refused token is one 401.
   */
  verifySignup(token: string, label: string, signal?: AbortSignal): Promise<void>;
  /**
   * The first passkey of an account signed up from a mailed invite token (#244): creates the
   * verified account for the invited address and signs in (session cookie), no mail. 400 on
   * `token` for a dead token, 409 when the address has an account, 404 without passkeys, 403
   * while passkey-only accounts are off.
   */
  signUpWithInvite(token: string, label: string, signal?: AbortSignal): Promise<void>;
  /**
   * A new passkey with the mailed reset token: ends every session, then signs this browser in
   * (session cookie). Every refused token is one 401; 403 while the rollout gate keeps an
   * unconfirmed account's recovery closed; 409 at the passkey limit.
   */
  recover(token: string, options: RecoverOptions, signal?: AbortSignal): Promise<void>;
  /** The account's passkeys, oldest first. */
  list(): Promise<Passkey[]>;
  /** A fresh passkey re-authentication of this session (409 without passkeys). */
  confirm(signal?: AbortSignal): Promise<PasskeyProof>;
  /**
   * Adds a passkey after confirming an existing factor (a session alone never adds a way in):
   * with a passkey that is two browser prompts, the confirmation and the new passkey. 400 on
   * `current_password` or `passkey` for a refused factor, 409 at the limit.
   */
  add(factor: AddPasskeyFactor, label: string, signal?: AbortSignal): Promise<Passkey>;
  /** 400 on `label`, 404 for an unknown passkey. */
  rename(passkeyId: string, label: string): Promise<Passkey>;
  /**
   * Revokes one passkey. `signedOut`: this browser's session signed in with it and ended (the
   * server expired its cookie). 409 when it is the account's last way to sign in.
   */
  remove(passkeyId: string): Promise<{ signedOut: boolean }>;
  /**
   * Passwordless account: sets a password, confirmed with a passkey prompt. The server replaces
   * this browser's session cookie and ends every other session. 409 when a password is set.
   */
  setPassword(newPassword: string, signal?: AbortSignal): Promise<void>;
  /**
   * Removes the password, confirmed with a passkey prompt; the session cookie is replaced as
   * with setPassword. 403 while the rollout gate is off, 409 when it is the last way in.
   */
  removePassword(signal?: AbortSignal): Promise<void>;
}

/** The label a finish sends: trimmed, and left out when blank (the server names it). */
function labelField(label: string): { label?: string } {
  const l = label.trim();
  return l ? { label: l } : {};
}

export function toWireProof(p: PasskeyProof): WirePasskeyProof {
  return { challenge_id: p.challengeId, response: p.response };
}

export function createPasskeyClient(
  options: Pick<HttpClientOptions, 'baseUrl' | 'fetch'> & { webauthn?: WebAuthnBrowser } = {},
): PasskeyClient {
  const call = createCaller(options);
  const browser = options.webauthn ?? NO_WEBAUTHN;

  /** A registration: begin (with `body`), the browser's create, then finish with the label. */
  async function register(begin: string, finish: string, body: unknown, label: string, signal?: AbortSignal) {
    const r = await call(begin, { method: 'POST', json: body });
    const b = parsedBody(r, begin, (v) => (isWireCreationBegin(v) ? v : undefined));
    const response = await browser.create(b.options.publicKey, signal);
    return call(finish, { method: 'POST', json: { challenge_id: b.challenge_id, ...labelField(label), response } });
  }

  async function assertion(begin: string, signal?: AbortSignal): Promise<PasskeyProof> {
    const r = await call(begin, { method: 'POST', json: {} });
    const b = parsedBody(r, begin, (v) => (isWireRequestBegin(v) ? v : undefined));
    const response = await browser.get(b.options.publicKey, signal);
    return { challengeId: b.challenge_id, response };
  }

  async function confirm(signal?: AbortSignal) {
    return assertion(endpoints.reauthPasskeyBegin(), signal);
  }

  return {
    supported: () => browser.supported(),
    async signIn(signal) {
      const proof = await assertion(endpoints.passkeyLoginBegin(), signal);
      await call(endpoints.passkeyLoginFinish(), { method: 'POST', json: toWireProof(proof) });
    },
    async verifySignup(token, label, signal) {
      await register(endpoints.verifyPasskeyBegin(), endpoints.verifyPasskeyFinish(), { token }, label, signal);
    },
    async signUpWithInvite(token, label, signal) {
      await register(endpoints.invitePasskeyBegin(), endpoints.invitePasskeyFinish(), { token }, label, signal);
    },
    async recover(token, { revokeExisting, label }, signal) {
      await register(
        endpoints.recoverPasskeyBegin(),
        endpoints.recoverPasskeyFinish(),
        { token, revoke_existing_passkeys: revokeExisting },
        label,
        signal,
      );
    },
    async list() {
      const path = endpoints.accountPasskeys();
      const r = await call(path);
      return parsedBody(r, path, (v) => (isWirePasskeysResponse(v) ? v.passkeys.map(mapPasskey) : undefined));
    },
    confirm,
    async add(factor, label, signal) {
      const body = factor.kind === 'password' ? { current_password: factor.password } : { passkey: toWireProof(await confirm(signal)) };
      const finish = endpoints.addPasskeyFinish();
      const r = await register(endpoints.addPasskeyBegin(), finish, body, label, signal);
      return parsedBody(r, finish, (v) => (isWirePasskeyResponse(v) ? mapPasskey(v.passkey) : undefined));
    },
    async rename(passkeyId, label) {
      const path = endpoints.accountPasskey(passkeyId);
      const r = await call(path, { method: 'PATCH', json: { label: label.trim() } });
      return parsedBody(r, path, (v) => (isWirePasskeyResponse(v) ? mapPasskey(v.passkey) : undefined));
    },
    async remove(passkeyId) {
      const path = endpoints.accountPasskey(passkeyId);
      const r = await call(path, { method: 'DELETE' });
      return parsedBody(r, path, (v) => (isWireDeletePasskeyResponse(v) ? { signedOut: v.signed_out } : undefined));
    },
    async setPassword(newPassword, signal) {
      const proof = await confirm(signal);
      await call(endpoints.setPassword(), { method: 'POST', json: { new_password: newPassword, passkey: toWireProof(proof) } });
    },
    async removePassword(signal) {
      const proof = await confirm(signal);
      await call(endpoints.password(), { method: 'DELETE', json: { passkey: toWireProof(proof) } });
    },
  };
}

/** Fixture mode and the relay: no passkeys. The UI never offers them there (no capability). */
export function createUnavailablePasskeyClient(): PasskeyClient {
  const none = () => Promise.reject(new CeremonyError('unsupported', 'passkeys are not available here'));
  const notFound = (what: string) => Promise.reject(new ApiError(404, `unsupported:${what}`, 'passkeys are not available here', 'not_found'));
  return {
    supported: () => false,
    signIn: none,
    verifySignup: none,
    signUpWithInvite: none,
    recover: none,
    list: () => notFound('passkeys'),
    confirm: none,
    add: none,
    rename: () => notFound('passkeys'),
    remove: () => notFound('passkeys'),
    setPassword: none,
    removePassword: none,
  };
}
