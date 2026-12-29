/**
 * Passkeys (#238): the WebAuthn browser adapter, the passkey client's wire calls, and the pure
 * rules of domain/passkeys.ts. The screens are covered by passkeyScreens.test.ts.
 */
import { effectScope } from 'vue';
import { describe, expect, it, vi } from 'vitest';
import { ApiError } from '../src/api/errors';
import { createPasskeyClient, createUnavailablePasskeyClient } from '../src/api/passkeys';
import {
  CeremonyError,
  classifyCeremonyError,
  createBrowserWebAuthn,
  credentialToJSON,
  decodeCreationOptions,
  decodeRequestOptions,
  fromBase64Url,
  NO_WEBAUTHN,
  toBase64Url,
  type BrowserCredential,
  type CreationOptionsJSON,
  type RequestOptionsJSON,
} from '../src/api/webauthn';
import { isWireCreationBegin, isWireDeletePasskeyResponse, isWirePasskeysResponse, isWireRequestBegin, isWireServerInfo } from '../src/api/wire';
import { mapPasskey } from '../src/api/map';
import { useQuery } from '../src/queries/cache';
import { CookieNotKeptError, createSession, enterAfterSpentLink, type SessionAuth } from '../src/state/session';
import { settle } from './helpers';
import {
  confirmMethods,
  describePasskeyError,
  isLastPasskey,
  LAST_PASSKEY_GUARD,
  PASSKEY_CLONED,
  PASSKEY_NOT_ACCEPTED,
  passkeyLabelProblem,
  passkeyMeta,
  passwordCardMode,
  pastedVerifyMode,
  RECOVER_LINK_DEAD,
  VERIFY_LINK_DEAD,
  verifyModeOf,
} from '../src/domain/passkeys';
import { adrError, fakeServer, json } from './adrFixtures';
import { AUTH_CREDENTIAL, creationBegin, fakeWebAuthn, REG_CREDENTIAL, requestBegin, wirePasskey } from './passkeyHarness';

const bytes = (...b: number[]) => new Uint8Array(b).buffer;
const asArray = (buf: unknown) => Array.from(new Uint8Array(buf as ArrayBuffer));
const NOW = new Date(2026, 11, 12, 15, 0).getTime();

/* ───────── base64url ───────── */

describe('base64url (go-webauthn URLEncodedBase64)', () => {
  it('round-trips bytes unpadded with the URL alphabet', () => {
    const b = bytes(0xfb, 0xff, 0xbf, 0x00, 0x01);
    expect(toBase64Url(b)).toBe('-_-_AAE');
    expect(asArray(fromBase64Url('-_-_AAE'))).toEqual([0xfb, 0xff, 0xbf, 0x00, 0x01]);
    expect(toBase64Url(new Uint8Array([1, 2, 3]).subarray(1))).toBe('AgM');
    expect(toBase64Url(bytes())).toBe('');
  });

  it('accepts padded and standard base64 leniently', () => {
    expect(asArray(fromBase64Url('AQ=='))).toEqual([1]);
    expect(asArray(fromBase64Url('+/8'))).toEqual([0xfb, 0xff]);
  });

  it('refuses malformed input with a CeremonyError', () => {
    for (const bad of ['a', 'ab$c', 'AQ===', 42 as unknown as string]) {
      expect(() => fromBase64Url(bad)).toThrow(CeremonyError);
    }
  });
});

/* ───────── options and credentials ───────── */

describe('decoding the begin options (manual fallback)', () => {
  it('decodes challenge, user id and the exclude list; drops null members', () => {
    const o = decodeCreationOptions(creationBegin().options.publicKey as CreationOptionsJSON) as unknown as Record<string, unknown>;
    expect(asArray(o.challenge)).toEqual(asArray(fromBase64Url('Y2hhbGxlbmdl')));
    expect(asArray((o.user as { id: unknown }).id)).toEqual(asArray(fromBase64Url('dXNlci0x')));
    expect((o.user as { name: string }).name).toBe('a@example.com');
    const ex = o.excludeCredentials as { id: unknown; type: string }[];
    expect(ex[0]!.type).toBe('public-key');
    expect(asArray(ex[0]!.id)).toEqual(asArray(fromBase64Url('a2V5LTE')));
    expect('hints' in o).toBe(false);
    expect(o.timeout).toBe(300000);
  });

  it('decodes request options; a null allow list is left out (discoverable)', () => {
    const o = decodeRequestOptions(requestBegin().options.publicKey as RequestOptionsJSON) as unknown as Record<string, unknown>;
    expect(asArray(o.challenge)).toEqual(asArray(fromBase64Url('YXV0aA')));
    expect('allowCredentials' in o).toBe(false);
    const withAllow = decodeRequestOptions({ challenge: 'AQ', allowCredentials: [{ type: 'public-key', id: 'Ag', transports: ['usb'] }] });
    expect(asArray(withAllow.allowCredentials![0]!.id)).toEqual([2]);
    expect(withAllow.allowCredentials![0]!.transports).toEqual(['usb']);
  });
});

describe('credentialToJSON (WebAuthn L3 JSON, built by hand)', () => {
  it('a registration: attestation and transports', () => {
    const c: BrowserCredential = {
      id: 'AQI',
      rawId: bytes(1, 2),
      type: 'public-key',
      authenticatorAttachment: 'platform',
      getClientExtensionResults: () => ({ credProps: { rk: true } }),
      response: { clientDataJSON: bytes(3), attestationObject: bytes(4), getTransports: () => ['internal', 'hybrid'] },
    };
    expect(credentialToJSON(c)).toEqual({
      id: 'AQI',
      rawId: 'AQI',
      type: 'public-key',
      authenticatorAttachment: 'platform',
      clientExtensionResults: { credProps: { rk: true } },
      response: { clientDataJSON: 'Aw', attestationObject: 'BA', transports: ['internal', 'hybrid'] },
    });
  });

  it('an assertion: signature, authenticator data and a non-empty user handle only', () => {
    const base = { id: 'AQ', rawId: bytes(1), type: 'public-key', response: { clientDataJSON: bytes(3), authenticatorData: bytes(5), signature: bytes(6) } };
    expect(credentialToJSON({ ...base, response: { ...base.response, userHandle: bytes(7) } }).response).toEqual({
      clientDataJSON: 'Aw',
      authenticatorData: 'BQ',
      signature: 'Bg',
      userHandle: 'Bw',
    });
    const noHandle = credentialToJSON({ ...base, authenticatorAttachment: null, response: { ...base.response, userHandle: bytes() } });
    expect(noHandle.response.userHandle).toBeUndefined();
    expect(noHandle.authenticatorAttachment).toBeUndefined();
    expect(noHandle.clientExtensionResults).toEqual({});
  });

  it('an assertion without a signature is a failed ceremony', () => {
    expect(() => credentialToJSON({ id: 'AQ', rawId: bytes(1), type: 'public-key', response: { clientDataJSON: bytes(3) } })).toThrow(CeremonyError);
  });
});

describe('classifyCeremonyError (DOMException names)', () => {
  it.each([
    ['NotAllowedError', 'cancelled'],
    ['AbortError', 'cancelled'],
    ['InvalidStateError', 'duplicate'],
    ['NotSupportedError', 'unsupported'],
    ['SecurityError', 'failed'],
    ['TypeError', 'failed'],
  ])('%s → %s', (name, kind) => {
    expect(classifyCeremonyError(new DOMException('x', name)).kind).toBe(kind);
  });

  it('keeps a CeremonyError and classifies non-errors as failed', () => {
    const e = new CeremonyError('duplicate', 'd');
    expect(classifyCeremonyError(e)).toBe(e);
    expect(classifyCeremonyError('boom').kind).toBe('failed');
    expect(classifyCeremonyError(null).kind).toBe('failed');
  });
});

/* ───────── the real browser adapter ───────── */

function browserCred(kind: 'create' | 'get'): BrowserCredential {
  return kind === 'create'
    ? { id: 'AQ', rawId: bytes(1), type: 'public-key', response: { clientDataJSON: bytes(2), attestationObject: bytes(3) } }
    : { id: 'AQ', rawId: bytes(1), type: 'public-key', response: { clientDataJSON: bytes(2), authenticatorData: bytes(3), signature: bytes(4) } };
}

describe('createBrowserWebAuthn', () => {
  function globalsWith(over: Record<string, unknown> = {}) {
    const credentials = {
      create: vi.fn(async (_o: CredentialCreationOptions) => browserCred('create') as unknown as Credential),
      get: vi.fn(async (_o: CredentialRequestOptions) => browserCred('get') as unknown as Credential),
    };
    const PKC = Object.assign(function PublicKeyCredential() {}, over);
    return { credentials, PKC, globals: () => ({ isSecureContext: true, PublicKeyCredential: PKC, credentials }) };
  }

  it('supported only in a secure context with PublicKeyCredential and navigator.credentials', () => {
    const { globals, credentials, PKC } = globalsWith();
    expect(createBrowserWebAuthn(globals).supported()).toBe(true);
    expect(createBrowserWebAuthn(() => ({ ...globals(), isSecureContext: false })).supported()).toBe(false);
    expect(createBrowserWebAuthn(() => ({ isSecureContext: true, credentials })).supported()).toBe(false);
    expect(createBrowserWebAuthn(() => ({ isSecureContext: true, PublicKeyCredential: PKC })).supported()).toBe(false);
    // jsdom/happy-dom: no PublicKeyCredential at all.
    expect(createBrowserWebAuthn().supported()).toBe(false);
  });

  it('an unsupported browser rejects with unsupported without touching navigator.credentials', async () => {
    const { globals, credentials } = globalsWith();
    const b = createBrowserWebAuthn(() => ({ ...globals(), isSecureContext: false }));
    await expect(b.get({ challenge: 'AQ' })).rejects.toMatchObject({ kind: 'unsupported' });
    expect(credentials.get).not.toHaveBeenCalled();
    await expect(NO_WEBAUTHN.create(creationBegin().options.publicKey as CreationOptionsJSON)).rejects.toMatchObject({ kind: 'unsupported' });
  });

  it('decodes by hand without the native parsers, passes the signal and returns JSON', async () => {
    const { globals, credentials } = globalsWith();
    const signal = new AbortController().signal;
    const out = await createBrowserWebAuthn(globals).create(creationBegin().options.publicKey as CreationOptionsJSON, signal);
    expect(out.response.attestationObject).toBe('Aw');
    const arg = credentials.create.mock.calls[0]![0];
    expect(arg.signal).toBe(signal);
    expect(arg.publicKey!.challenge).toBeInstanceOf(ArrayBuffer);
    const got = await createBrowserWebAuthn(globals).get(requestBegin().options.publicKey as RequestOptionsJSON);
    expect(got.response.signature).toBe('BA');
  });

  it('a credential that cannot be serialized is a failed ceremony, not a raw TypeError', async () => {
    const { globals, credentials } = globalsWith();
    const odd = browserCred('create');
    credentials.create.mockResolvedValueOnce({
      ...odd,
      response: { ...odd.response, getTransports: () => { throw new TypeError('Illegal invocation'); } },
    } as unknown as Credential);
    await expect(createBrowserWebAuthn(globals).create(creationBegin().options.publicKey as CreationOptionsJSON)).rejects.toMatchObject({
      name: 'CeremonyError',
      kind: 'failed',
    });
  });

  it('uses the native parsers when present, and falls back when they throw', async () => {
    const parsedCreate = { challenge: bytes(9), rp: { name: 'x' }, user: { id: bytes(1), name: 'a', displayName: 'a' }, pubKeyCredParams: [] };
    const native = globalsWith({ parseCreationOptionsFromJSON: vi.fn(() => parsedCreate), parseRequestOptionsFromJSON: vi.fn(() => { throw new TypeError('hints'); }) });
    await createBrowserWebAuthn(native.globals).create(creationBegin().options.publicKey as CreationOptionsJSON);
    expect(native.credentials.create.mock.calls[0]![0].publicKey).toBe(parsedCreate);
    await createBrowserWebAuthn(native.globals).get(requestBegin().options.publicKey as RequestOptionsJSON);
    expect(asArray(native.credentials.get.mock.calls[0]![0].publicKey!.challenge)).toEqual(asArray(fromBase64Url('YXV0aA')));
  });

  it('classifies what the browser throws, and a null credential is a cancel', async () => {
    const { globals, credentials } = globalsWith();
    credentials.get.mockRejectedValueOnce(new DOMException('timed out', 'NotAllowedError'));
    await expect(createBrowserWebAuthn(globals).get({ challenge: 'AQ' })).rejects.toMatchObject({ kind: 'cancelled' });
    credentials.create.mockRejectedValueOnce(new DOMException('excluded', 'InvalidStateError'));
    await expect(createBrowserWebAuthn(globals).create(creationBegin().options.publicKey as CreationOptionsJSON)).rejects.toMatchObject({ kind: 'duplicate' });
    credentials.get.mockResolvedValueOnce(null as unknown as Credential);
    await expect(createBrowserWebAuthn(globals).get({ challenge: 'AQ' })).rejects.toMatchObject({ kind: 'cancelled' });
    await expect(createBrowserWebAuthn(globals).get({ challenge: '$$' })).rejects.toMatchObject({ kind: 'failed' });
  });
});

/* ───────── wire guards ───────── */

describe('passkey wire guards', () => {
  it('accept the begin bodies and refuse broken ones', () => {
    expect(isWireCreationBegin(creationBegin())).toBe(true);
    expect(isWireRequestBegin(requestBegin())).toBe(true);
    expect(isWireCreationBegin({ ...creationBegin(), challenge_id: '' })).toBe(false);
    expect(isWireCreationBegin({ challenge_id: 'x', options: { publicKey: { challenge: 'AQ' } } })).toBe(false);
    expect(isWireRequestBegin({ challenge_id: 'x', options: { challenge: 'AQ' } })).toBe(false);
    expect(isWireRequestBegin({ challenge_id: 'x', options: { publicKey: { challenge: 'AQ', allowCredentials: 'all' } } })).toBe(false);
  });

  it('accept the list, map icons, and refuse a passkey without its flags', () => {
    expect(isWirePasskeysResponse({ passkeys: [wirePasskey(), wirePasskey({ id: 'k', icon: 'key', last_used_at: null })] })).toBe(true);
    expect(isWirePasskeysResponse({ passkeys: [{ ...wirePasskey(), current: undefined }] })).toBe(false);
    expect(isWirePasskeysResponse({ passkeys: [wirePasskey({ created_at: 'yesterday' })] })).toBe(false);
    expect(mapPasskey(wirePasskey({ icon: 'key' }) as never).icon).toBe('key');
    expect(mapPasskey(wirePasskey({ icon: 'phone' }) as never).icon).toBe('device');
    expect(isWireDeletePasskeyResponse({ signed_out: false })).toBe(true);
    expect(isWireDeletePasskeyResponse({})).toBe(false);
  });

  it('server info: passkeys and passwordless_signup are optional booleans', () => {
    expect(isWireServerInfo({ kind: 'cloud', login: 'password', api_version: 1, passkeys: true, passwordless_signup: true })).toBe(true);
    expect(isWireServerInfo({ kind: 'cloud', login: 'password', api_version: 1 })).toBe(true);
    expect(isWireServerInfo({ kind: 'cloud', login: 'password', api_version: 1, passkeys: 'yes' })).toBe(false);
  });
});

/* ───────── the passkey client ───────── */

const P = '/api/v1';

function client(routes: Record<string, unknown>, supported = true) {
  const server = fakeServer(routes as never);
  const wa = fakeWebAuthn(supported);
  return { server, wa, pk: createPasskeyClient({ fetch: server.fetch, webauthn: wa.browser }) };
}
const sent = (server: ReturnType<typeof fakeServer>, path: string, i = 0) => {
  const calls = server.fetch.mock.calls.filter((c) => String(c[0]) === path);
  const init = calls[i]![1] as RequestInit;
  return { method: init.method ?? 'GET', body: init.body === undefined ? undefined : JSON.parse(String(init.body)) };
};

describe('PasskeyClient: one ceremony per method (cloud/internal/api/passkey.go)', () => {
  it('signIn: begin with an empty body, get, then finish with the proof', async () => {
    const { server, wa, pk } = client({ [`${P}/auth/passkey/login/begin`]: requestBegin('c1'), [`${P}/auth/passkey/login/finish`]: { user: {} } });
    await pk.signIn();
    expect(sent(server, `${P}/auth/passkey/login/begin`)).toEqual({ method: 'POST', body: {} });
    expect(wa.calls.map((c) => c.kind)).toEqual(['get']);
    expect(sent(server, `${P}/auth/passkey/login/finish`)).toEqual({ method: 'POST', body: { challenge_id: 'c1', response: AUTH_CREDENTIAL } });
  });

  it('verifySignup: the token, then the trimmed label; a blank label is left out', async () => {
    const routes = { [`${P}/auth/verify-email/passkey/begin`]: creationBegin('v1'), [`${P}/auth/verify-email/passkey/finish`]: { user: {} } };
    const { server, wa, pk } = client(routes);
    await pk.verifySignup('za_v_tok', '  iPhone 16 ');
    expect(sent(server, `${P}/auth/verify-email/passkey/begin`).body).toEqual({ token: 'za_v_tok' });
    expect(wa.calls[0]!.kind).toBe('create');
    expect(sent(server, `${P}/auth/verify-email/passkey/finish`).body).toEqual({ challenge_id: 'v1', label: 'iPhone 16', response: REG_CREDENTIAL });
    await pk.verifySignup('za_v_tok', '   ');
    expect(sent(server, `${P}/auth/verify-email/passkey/finish`, 1).body).toEqual({ challenge_id: 'v1', response: REG_CREDENTIAL });
  });

  it('recover: token and revoke flag on begin', async () => {
    const routes = { [`${P}/auth/recover/passkey/begin`]: creationBegin('r1'), [`${P}/auth/recover/passkey/finish`]: { user: {} } };
    const { server, pk } = client(routes);
    await pk.recover('za_r_tok', { revokeExisting: true, label: '' });
    expect(sent(server, `${P}/auth/recover/passkey/begin`).body).toEqual({ token: 'za_r_tok', revoke_existing_passkeys: true });
    expect(sent(server, `${P}/auth/recover/passkey/finish`).body).toEqual({ challenge_id: 'r1', response: REG_CREDENTIAL });
  });

  it('add with a password: current_password on begin, one prompt', async () => {
    const routes = { [`${P}/account/passkeys/add/begin`]: creationBegin('a1'), [`${P}/account/passkeys/add/finish`]: () => json({ passkey: wirePasskey({ id: 'new', label: 'Key' }) }, 201) };
    const { server, wa, pk } = client(routes);
    const p = await pk.add({ kind: 'password', password: 'pw' }, 'Key');
    expect(p).toMatchObject({ id: 'new', label: 'Key' });
    expect(sent(server, `${P}/account/passkeys/add/begin`).body).toEqual({ current_password: 'pw' });
    expect(wa.calls.map((c) => c.kind)).toEqual(['create']);
  });

  it('add with a passkey: re-auth first (two prompts), the proof on begin', async () => {
    const routes = {
      [`${P}/account/reauth/passkey/begin`]: requestBegin('ra'),
      [`${P}/account/passkeys/add/begin`]: creationBegin('a1'),
      [`${P}/account/passkeys/add/finish`]: () => json({ passkey: wirePasskey({ id: 'new' }) }, 201),
    };
    const { server, wa, pk } = client(routes);
    await pk.add({ kind: 'passkey' }, '');
    expect(sent(server, `${P}/account/reauth/passkey/begin`).body).toEqual({});
    expect(sent(server, `${P}/account/passkeys/add/begin`).body).toEqual({ passkey: { challenge_id: 'ra', response: AUTH_CREDENTIAL } });
    expect(wa.calls.map((c) => c.kind)).toEqual(['get', 'create']);
  });

  it('a cancelled re-auth never begins the add', async () => {
    const { server, wa, pk } = client({ [`${P}/account/reauth/passkey/begin`]: requestBegin('ra') });
    wa.fail('cancelled');
    await expect(pk.add({ kind: 'passkey' }, '')).rejects.toMatchObject({ kind: 'cancelled' });
    expect(server.urls()).toEqual([`${P}/account/reauth/passkey/begin`]);
  });

  it('list, rename (trimmed), remove', async () => {
    const one = `${P}/account/passkeys/pk%2F1`;
    const { server, pk } = client({
      [`${P}/account/passkeys`]: { passkeys: [wirePasskey()] },
      [one]: (_u: string, init?: RequestInit) => (init?.method === 'DELETE' ? json({ signed_out: true }) : json({ passkey: wirePasskey({ label: 'New' }) })),
    });
    expect((await pk.list())[0]).toMatchObject({ id: 'pk-mac', label: 'MacBook Pro', current: true });
    expect((await pk.rename('pk/1', '  New ')).label).toBe('New');
    expect(sent(server, one)).toEqual({ method: 'PATCH', body: { label: 'New' } });
    expect(await pk.remove('pk/1')).toEqual({ signedOut: true });
    expect(sent(server, one, 1).method).toBe('DELETE');
  });

  it('setPassword and removePassword confirm with a passkey', async () => {
    const { server, pk } = client({
      [`${P}/account/reauth/passkey/begin`]: requestBegin('ra'),
      [`${P}/auth/password/set`]: { user: {} },
      [`${P}/auth/password`]: { status: 'ok' },
    });
    await pk.setPassword('a long new password');
    expect(sent(server, `${P}/auth/password/set`).body).toEqual({ new_password: 'a long new password', passkey: { challenge_id: 'ra', response: AUTH_CREDENTIAL } });
    await pk.removePassword();
    expect(sent(server, `${P}/auth/password`)).toEqual({ method: 'DELETE', body: { passkey: { challenge_id: 'ra', response: AUTH_CREDENTIAL } } });
  });

  it('server refusals are ApiErrors; a malformed begin never prompts', async () => {
    const { wa, pk } = client({
      [`${P}/auth/passkey/login/begin`]: () => json(adrError('unavailable', 'busy'), 503),
      [`${P}/auth/verify-email/passkey/begin`]: { challenge_id: 'x' },
    });
    await expect(pk.signIn()).rejects.toMatchObject({ status: 503 });
    await expect(pk.verifySignup('t', '')).rejects.toBeInstanceOf(ApiError);
    expect(wa.calls).toEqual([]);
  });

  it('the unavailable client (fixture, relay) refuses everything', async () => {
    const pk = createUnavailablePasskeyClient();
    expect(pk.supported()).toBe(false);
    await expect(pk.signIn()).rejects.toMatchObject({ kind: 'unsupported' });
    await expect(pk.list()).rejects.toMatchObject({ status: 404 });
  });
});

/* ───────── domain rules ───────── */

const apiErr = (status: number, code = 'bad_request', field?: string, retry?: number) => new ApiError(status, '/x', 'm', code as never, field, retry);

describe('describePasskeyError', () => {
  it('a cancelled prompt is a calm note per action, never an error', () => {
    const f = describePasskeyError(new CeremonyError('cancelled', ''), 'sign_in', NOW);
    expect(f).toMatchObject({ tone: 'neutral', lead: 'No passkey was used.' });
    expect(describePasskeyError(new CeremonyError('cancelled', ''), 'verify', NOW).message).toContain('Your link still works');
    expect(describePasskeyError(new CeremonyError('cancelled', ''), 'recover', NOW).message).toContain('Nothing changed');
  });

  it('browser failures: unsupported, duplicate, failed', () => {
    expect(describePasskeyError(new CeremonyError('unsupported', ''), 'add', NOW).message).toContain('can’t use passkeys');
    expect(describePasskeyError(new CeremonyError('duplicate', ''), 'add', NOW).message).toContain('already holds a passkey');
    expect(describePasskeyError(new CeremonyError('failed', ''), 'add', NOW)).toMatchObject({ tone: 'error', message: 'The passkey prompt failed. Try again.' });
  });

  it('401: one answer per screen, with its follow-up link', () => {
    expect(describePasskeyError(apiErr(401, 'unauthorized'), 'sign_in', NOW)).toMatchObject({ message: PASSKEY_NOT_ACCEPTED, link: 'recover' });
    expect(describePasskeyError(apiErr(401, 'unauthorized'), 'verify', NOW)).toMatchObject({ message: VERIFY_LINK_DEAD, link: 'new_verify_link' });
    expect(describePasskeyError(apiErr(401, 'unauthorized'), 'recover', NOW)).toMatchObject({ message: RECOVER_LINK_DEAD, link: 'new_reset_link' });
    expect(describePasskeyError(apiErr(401, 'unauthorized'), 'add', NOW).message).toBe('This confirmation expired or no longer works. Try again.');
  });

  it('403: a possibly copied passkey, the rollout gate, an unconfirmed address', () => {
    expect(describePasskeyError(apiErr(403, 'forbidden'), 'sign_in', NOW).message).toBe(PASSKEY_CLONED);
    expect(describePasskeyError(apiErr(403, 'forbidden'), 'remove_password', NOW).message).toContain('doesn’t allow removing');
    expect(describePasskeyError(apiErr(403, 'forbidden'), 'recover', NOW).message).toContain('isn’t confirmed yet');
    expect(describePasskeyError(apiErr(403, 'email_unverified'), 'add', NOW).message).toBe('Confirm your email address first.');
  });

  it('409: the last-factor rule and the limits', () => {
    expect(describePasskeyError(apiErr(409, 'conflict'), 'revoke', NOW).message).toContain(LAST_PASSKEY_GUARD);
    expect(describePasskeyError(apiErr(409, 'conflict'), 'remove_password', NOW).message).toContain('only way to sign in');
    expect(describePasskeyError(apiErr(409, 'conflict'), 'set_password', NOW).message).toContain('already has a password');
    expect(describePasskeyError(apiErr(409, 'conflict'), 'recover', NOW).message).toContain('Revoke all existing passkeys');
  });

  it('400 by field, 404, 429 and 503 with their waits, network and cookie failures', () => {
    expect(describePasskeyError(apiErr(400, 'bad_request', 'current_password'), 'add', NOW)).toMatchObject({ field: 'current_password' });
    expect(describePasskeyError(apiErr(400, 'bad_request', 'label'), 'rename', NOW)).toMatchObject({ field: 'label' });
    expect(describePasskeyError(apiErr(400, 'bad_request', 'new_password'), 'set_password', NOW)).toMatchObject({ field: 'new_password' });
    expect(describePasskeyError(apiErr(400, 'bad_request', 'passkey'), 'remove_password', NOW).message).toContain('passkey of this account');
    expect(describePasskeyError(apiErr(400, 'bad_request', 'response'), 'sign_in', NOW)).toMatchObject({ message: PASSKEY_NOT_ACCEPTED, link: 'recover' });
    expect(describePasskeyError(apiErr(404, 'not_found'), 'revoke', NOW)).toMatchObject({ stale: true });
    expect(describePasskeyError(apiErr(404, 'not_found'), 'sign_in', NOW).message).toContain('aren’t available');
    const limited = describePasskeyError(apiErr(429, 'rate_limited', undefined, 90), 'sign_in', NOW);
    expect(limited.message).toBe('Too many sign-in attempts.');
    expect(limited.retryAt).toBe(NOW + 90_000);
    const busy = describePasskeyError(apiErr(503, 'unavailable', undefined, 5), 'sign_in', NOW);
    expect(busy.retryAt).toBe(NOW + 5_000);
    expect(describePasskeyError(new TypeError('fetch failed'), 'sign_in', NOW).tone).toBe('error');
    expect(describePasskeyError(new CookieNotKeptError(), 'sign_in', NOW).message).toContain('cookie');
  });
});

describe('labels, guards, modes and dates', () => {
  it('passkeyLabelProblem: optional unless renaming, 64 runes, no control characters', () => {
    expect(passkeyLabelProblem('  ', false)).toBeNull();
    expect(passkeyLabelProblem('  ', true)).toBe('Enter a name.');
    expect(passkeyLabelProblem('🔑'.repeat(64), true)).toBeNull();
    expect(passkeyLabelProblem('a'.repeat(65), false)).toContain('64');
    expect(passkeyLabelProblem('a\u0007b', false)).toContain('control');
  });

  it('the last-factor guard and the password card mode', () => {
    expect(isLastPasskey({ hasPassword: false, passkeyCount: 1 })).toBe(true);
    expect(isLastPasskey({ hasPassword: false, passkeyCount: 2 })).toBe(false);
    expect(isLastPasskey({ hasPassword: true, passkeyCount: 1 })).toBe(false);
    expect(passwordCardMode({ hasPassword: false, passkeyCount: 2 })).toBe('none');
    expect(passwordCardMode({ hasPassword: true, passkeyCount: 1 })).toBe('hybrid');
    expect(passwordCardMode({ hasPassword: true, passkeyCount: 0 })).toBe('only');
    expect(confirmMethods({ hasPassword: true, passkeyCount: 1 })).toEqual(['passkey', 'password']);
    expect(confirmMethods({ hasPassword: false, passkeyCount: 1 })).toEqual(['passkey']);
    expect(confirmMethods({ hasPassword: true, passkeyCount: 0 })).toEqual(['password']);
  });

  it('passkeyMeta: added and last used, relative to today', () => {
    const at = (d: number, h = 9, m = 12) => new Date(2026, 11, d, h, m).toISOString();
    expect(passkeyMeta({ created_at: new Date(2026, 2, 3).toISOString(), last_used_at: at(12) }, NOW)).toBe('Added 3 Mar 2026 · Last used today, 09:12');
    expect(passkeyMeta({ created_at: at(12), last_used_at: null }, NOW)).toBe('Added today · Not used yet');
    expect(passkeyMeta({ created_at: at(1), last_used_at: at(11, 18, 5) }, NOW)).toBe('Added 1 Dec 2026 · Last used yesterday, 18:05');
    expect(passkeyMeta({ created_at: at(1), last_used_at: at(2) }, NOW)).toBe('Added 1 Dec 2026 · Last used 2 Dec 2026');
  });

  it('verify mode from the link and from a pasted link', () => {
    expect(verifyModeOf('passkey')).toBe('passkey');
    expect(verifyModeOf(['passkey'])).toBe('password');
    expect(verifyModeOf(undefined)).toBe('password');
    expect(pastedVerifyMode('https://z.test/#/verify-email?token=za_v_x&mode=passkey')).toBe('passkey');
    expect(pastedVerifyMode('https://z.test/#/verify?token=za_v_x')).toBeNull();
    expect(pastedVerifyMode('za_v_abc')).toBeNull();
  });
});

describe('enterAfterSpentLink', () => {
  const client = (me: () => Promise<boolean>): SessionAuth => ({
    serverInfo: async () => ({ kind: 'cloud', login: 'password', apiVersion: 1, sinkTypes: [], analytics: true, passkeys: true, passwordlessSignup: true }),
    me,
    login: async () => {},
    logout: async () => {},
    verifyEmail: async () => {},
  });

  it('a failed check boots again, and the boot drops the previous account\'s cached data', async () => {
    let account = 'A';
    const scope = effectScope();
    const projects = scope.run(() => useQuery(() => ({ key: 'projects', fetch: async () => account })))!;
    await settle();
    expect(projects.value.data).toBe('A');

    // Recovery signed this browser in as another account; its first /me fails (offline).
    account = 'B';
    let calls = 0;
    const s = createSession(client(async () => {
      if (calls++ === 0) throw new TypeError('Failed to fetch');
      return true;
    }));
    await enterAfterSpentLink(s, 'passkey_recovered');
    await settle();
    expect(s.state.phase).toBe('ready');
    expect(projects.value.data).toBeUndefined();
    scope.stop();
    // The dashboard that mounts now loads the new account's data.
    const fresh = effectScope();
    const again = fresh.run(() => useQuery(() => ({ key: 'projects', fetch: async () => account })))!;
    await settle();
    expect(again.value.data).toBe('B');
    fresh.stop();
  });
});
