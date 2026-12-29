/**
 * Passkey fixtures (#238): the cloud's ceremony bodies (cloud/internal/api/passkey.go), a fake
 * browser prompt behind the WebAuthnBrowser seam, and a mount with it injected.
 */
import { buildApi } from '../src/api';
import type { FetchLike } from '../src/api/http';
import { CeremonyError, type CredentialJSON, type WebAuthnBrowser } from '../src/api/webauthn';
import { adrCloudMe } from './adrFixtures';
import { track } from './authHarness';
import { mountRoot, type Mounted } from './helpers';

/** GET /api/v1/server of a cloud with passkeys; `passwordless` adds passwordless_signup. */
export const passkeyServerInfo = (passwordless = true) => ({
  kind: 'cloud',
  login: 'password',
  api_version: 1,
  passkeys: true,
  ...(passwordless ? { passwordless_signup: true } : {}),
});

/** A registration begin (go-webauthn's JSON: base64url binary fields, some null members). */
export const creationBegin = (id = 'reg-1') => ({
  challenge_id: id,
  options: {
    publicKey: {
      challenge: 'Y2hhbGxlbmdl',
      rp: { name: 'ZeroAggro', id: 'zeroaggro.test' },
      user: { id: 'dXNlci0x', name: 'a@example.com', displayName: 'a@example.com' },
      pubKeyCredParams: [{ type: 'public-key', alg: -7 }],
      excludeCredentials: [{ type: 'public-key', id: 'a2V5LTE' }],
      authenticatorSelection: { residentKey: 'required', userVerification: 'preferred' },
      timeout: 300000,
      hints: null,
    },
  },
});

/** An assertion begin (discoverable: no allow list). */
export const requestBegin = (id = 'auth-1') => ({
  challenge_id: id,
  options: { publicKey: { challenge: 'YXV0aA', rpId: 'zeroaggro.test', userVerification: 'preferred', allowCredentials: null } },
});

export const REG_CREDENTIAL: CredentialJSON = {
  id: 'bmV3',
  rawId: 'bmV3',
  type: 'public-key',
  clientExtensionResults: {},
  response: { clientDataJSON: 'Y2Q', attestationObject: 'YW8', transports: ['internal'] },
};

export const AUTH_CREDENTIAL: CredentialJSON = {
  id: 'a2V5LTE',
  rawId: 'a2V5LTE',
  type: 'public-key',
  clientExtensionResults: {},
  response: { clientDataJSON: 'Y2Q', authenticatorData: 'YWQ', signature: 'c2ln', userHandle: 'dXNlci0x' },
};

/** A wire passkey (store.Passkey JSON). */
export const wirePasskey = (over: Record<string, unknown> = {}) => ({
  id: 'pk-mac',
  label: 'MacBook Pro',
  icon: 'device',
  created_at: '2026-03-03T09:00:00Z',
  last_used_at: '2026-12-12T09:12:00Z',
  backup_eligible: true,
  backup_state: true,
  clone_warning: false,
  current: true,
  ...over,
});

/** GET /me of a cloud account with these factors. */
export const meWith = (hasPassword: boolean, passkeyCount: number) => {
  const me = adrCloudMe();
  return { ...me, user: { ...me.user, has_password: hasPassword }, passkey_count: passkeyCount };
};

type Step = (kind: 'create' | 'get', signal?: AbortSignal) => Promise<CredentialJSON>;

/**
 * A fake browser prompt. Every call succeeds with REG_CREDENTIAL / AUTH_CREDENTIAL unless a step
 * was queued: `fail(kind)` rejects the next one with a CeremonyError, `hold()` keeps it open
 * until the returned `release` / `reject` (or the signal aborts it).
 */
export function fakeWebAuthn(supported = true) {
  const calls: { kind: 'create' | 'get'; options: unknown; signal?: AbortSignal }[] = [];
  const queue: Step[] = [];
  const ok: Step = (kind) => Promise.resolve(kind === 'create' ? REG_CREDENTIAL : AUTH_CREDENTIAL);
  function next(kind: 'create' | 'get', options: unknown, signal?: AbortSignal) {
    calls.push({ kind, options, signal });
    return (queue.shift() ?? ok)(kind, signal);
  }
  const browser: WebAuthnBrowser = {
    supported: () => supported,
    create: (o, s) => next('create', o, s),
    get: (o, s) => next('get', o, s),
  };
  return {
    browser,
    calls,
    fail(kind: CeremonyError['kind']) {
      queue.push(() => Promise.reject(new CeremonyError(kind, `fake ${kind}`)));
    },
    hold() {
      const held = { release: () => {}, reject: (_e: unknown) => {}, aborted: false };
      queue.push(
        (kind, signal) =>
          new Promise<CredentialJSON>((resolve, reject) => {
            held.release = () => resolve(kind === 'create' ? REG_CREDENTIAL : AUTH_CREDENTIAL);
            held.reject = reject;
            signal?.addEventListener('abort', () => {
              held.aborted = true;
              reject(new CeremonyError('cancelled', 'aborted'));
            });
          }),
      );
      return held;
    },
  };
}

/** Mounts Root in http mode against `fetch` at `path`, with `webauthn` as the browser prompt. */
export async function mountWithPasskeys(fetch: FetchLike, path: string, webauthn: WebAuthnBrowser): Promise<Mounted> {
  const ctx = await buildApi({ mode: 'http', fetch, webauthn });
  return track(await mountRoot(path, ctx));
}
