/**
 * The browser side of a passkey ceremony (WebAuthn, ADR 0016): the one place that touches
 * `navigator.credentials` and `PublicKeyCredential`. No dependency, no network: the options come
 * from the cloud's begin endpoints (go-webauthn's JSON, binary fields as unpadded base64url) and
 * the answer goes back to its finish endpoints as the WebAuthn Level 3 JSON shape go-webauthn
 * parses.
 *
 * Everything else talks to the `WebAuthnBrowser` interface, so tests (and fixture mode) inject a
 * fake instead of a real authenticator. A failed browser step is a `CeremonyError` with a `kind`
 * the UI switches on; it never carries anything the authenticator returned.
 */

/** A base64url string as go-webauthn sends and accepts it (URLEncodedBase64, unpadded). */
export type Base64Url = string;

/** A credential descriptor of an allow or exclude list, as JSON. */
export interface CredentialDescriptorJSON {
  type: string;
  id: Base64Url;
  transports?: string[];
}

/** PublicKeyCredentialCreationOptionsJSON: the `publicKey` of a registration begin. */
export interface CreationOptionsJSON {
  challenge: Base64Url;
  rp: { id?: string; name: string };
  user: { id: Base64Url; name: string; displayName: string };
  pubKeyCredParams: { type: string; alg: number }[];
  excludeCredentials?: CredentialDescriptorJSON[] | null;
  [extra: string]: unknown;
}

/** PublicKeyCredentialRequestOptionsJSON: the `publicKey` of an assertion begin. */
export interface RequestOptionsJSON {
  challenge: Base64Url;
  allowCredentials?: CredentialDescriptorJSON[] | null;
  [extra: string]: unknown;
}

/** The browser's credential as JSON (RegistrationResponseJSON or AuthenticationResponseJSON). */
export interface CredentialJSON {
  id: string;
  rawId: Base64Url;
  type: string;
  authenticatorAttachment?: string;
  clientExtensionResults: Record<string, unknown>;
  response: {
    clientDataJSON: Base64Url;
    /** Registration only. */
    attestationObject?: Base64Url;
    transports?: string[];
    /** Assertion only. */
    authenticatorData?: Base64Url;
    signature?: Base64Url;
    userHandle?: Base64Url;
  };
}

/** Why a browser step failed. The UI switches on it; the message is for logs only. */
export type CeremonyErrorKind =
  /** Cancelled, timed out, or no passkey for this site here: browsers report all three alike. */
  | 'cancelled'
  /** The browser (or this page's context, e.g. plain http) cannot run passkeys. */
  | 'unsupported'
  /** Registration: the authenticator already holds a passkey of this account (excluded). */
  | 'duplicate'
  /** Anything else: a broken authenticator answer, a refused origin. */
  | 'failed';

export class CeremonyError extends Error {
  override readonly name = 'CeremonyError';
  constructor(
    readonly kind: CeremonyErrorKind,
    message: string,
  ) {
    super(message);
  }
}

/** The browser's passkey prompt, behind one seam. */
export interface WebAuthnBrowser {
  /** Whether this browser, on this page, can run a passkey ceremony at all. */
  supported(): boolean;
  /** navigator.credentials.create; rejects with a CeremonyError. */
  create(options: CreationOptionsJSON, signal?: AbortSignal): Promise<CredentialJSON>;
  /** navigator.credentials.get; rejects with a CeremonyError. */
  get(options: RequestOptionsJSON, signal?: AbortSignal): Promise<CredentialJSON>;
}

/* ───────── base64url ───────── */

/** Unpadded base64url of `bytes`. */
export function toBase64Url(bytes: ArrayBuffer | ArrayBufferView): Base64Url {
  const u8 = bytes instanceof ArrayBuffer ? new Uint8Array(bytes) : new Uint8Array(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  let bin = '';
  for (let i = 0; i < u8.length; i++) bin += String.fromCharCode(u8[i]!);
  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

/** The bytes of a base64url (or, leniently, standard base64) string, padded or not. */
export function fromBase64Url(s: string): ArrayBuffer {
  if (typeof s !== 'string' || !/^[A-Za-z0-9_+/-]*={0,2}$/.test(s)) throw new CeremonyError('failed', 'malformed base64url in the passkey options');
  let b64 = s.replace(/=+$/, '').replace(/-/g, '+').replace(/_/g, '/');
  if (b64.length % 4 === 1) throw new CeremonyError('failed', 'malformed base64url in the passkey options');
  while (b64.length % 4) b64 += '=';
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out.buffer;
}

/* ───────── JSON → browser options (manual fallback) ───────── */

/** `o` without its null and undefined members (go-webauthn writes some as null). */
function withoutNulls<T extends Record<string, unknown>>(o: T): T {
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(o)) if (v !== null && v !== undefined) out[k] = v;
  return out as T;
}

const descriptors = (list: CredentialDescriptorJSON[]): PublicKeyCredentialDescriptor[] =>
  list.map((c) => withoutNulls({ ...c, id: fromBase64Url(c.id) }) as unknown as PublicKeyCredentialDescriptor);

/** The creation options navigator.credentials.create takes, decoded by hand. */
export function decodeCreationOptions(o: CreationOptionsJSON): PublicKeyCredentialCreationOptions {
  const out = withoutNulls({ ...o, challenge: fromBase64Url(o.challenge), user: { ...o.user, id: fromBase64Url(o.user.id) } }) as Record<string, unknown>;
  if (Array.isArray(o.excludeCredentials)) out.excludeCredentials = descriptors(o.excludeCredentials);
  return out as unknown as PublicKeyCredentialCreationOptions;
}

/** The request options navigator.credentials.get takes, decoded by hand. */
export function decodeRequestOptions(o: RequestOptionsJSON): PublicKeyCredentialRequestOptions {
  const out = withoutNulls({ ...o, challenge: fromBase64Url(o.challenge) }) as Record<string, unknown>;
  if (Array.isArray(o.allowCredentials)) out.allowCredentials = descriptors(o.allowCredentials);
  return out as unknown as PublicKeyCredentialRequestOptions;
}

/* ───────── browser credential → JSON ───────── */

/** What credentialToJSON reads of a PublicKeyCredential (a structural type, so tests can fake it). */
export interface BrowserCredential {
  id: string;
  rawId: ArrayBuffer;
  type: string;
  authenticatorAttachment?: string | null;
  getClientExtensionResults?: () => unknown;
  response: {
    clientDataJSON: ArrayBuffer;
    attestationObject?: ArrayBuffer;
    getTransports?: () => string[];
    authenticatorData?: ArrayBuffer;
    signature?: ArrayBuffer;
    userHandle?: ArrayBuffer | null;
  };
}

/**
 * The credential in the JSON shape go-webauthn parses. Built by hand rather than with
 * PublicKeyCredential.toJSON: some password-manager extensions replace the credential with an
 * object whose toJSON is missing or wrong.
 */
export function credentialToJSON(c: BrowserCredential): CredentialJSON {
  const r = c.response;
  const ext = typeof c.getClientExtensionResults === 'function' ? c.getClientExtensionResults() : {};
  const out: CredentialJSON = {
    id: c.id,
    rawId: toBase64Url(c.rawId),
    type: c.type,
    clientExtensionResults: ext && typeof ext === 'object' ? (ext as Record<string, unknown>) : {},
    response: { clientDataJSON: toBase64Url(r.clientDataJSON) },
  };
  if (c.authenticatorAttachment) out.authenticatorAttachment = c.authenticatorAttachment;
  if (r.attestationObject) {
    out.response.attestationObject = toBase64Url(r.attestationObject);
    if (typeof r.getTransports === 'function') out.response.transports = r.getTransports();
  } else {
    if (!r.authenticatorData || !r.signature) throw new CeremonyError('failed', 'the authenticator answered without a signature');
    out.response.authenticatorData = toBase64Url(r.authenticatorData);
    out.response.signature = toBase64Url(r.signature);
    if (r.userHandle && r.userHandle.byteLength > 0) out.response.userHandle = toBase64Url(r.userHandle);
  }
  return out;
}

/* ───────── errors ───────── */

/** Maps what navigator.credentials threw to a CeremonyError (DOMException names, WebAuthn §5.1). */
export function classifyCeremonyError(err: unknown): CeremonyError {
  if (err instanceof CeremonyError) return err;
  const name = err && typeof err === 'object' && 'name' in err ? String((err as { name: unknown }).name) : '';
  const message = err instanceof Error ? err.message : String(err);
  switch (name) {
    case 'NotAllowedError':
    case 'AbortError':
      return new CeremonyError('cancelled', message);
    case 'InvalidStateError':
      return new CeremonyError('duplicate', message);
    case 'NotSupportedError':
      return new CeremonyError('unsupported', message);
    default:
      return new CeremonyError('failed', message);
  }
}

/* ───────── the real browser ───────── */

/** The globals the real adapter reads; injectable for tests. */
export interface WebAuthnGlobals {
  isSecureContext?: boolean;
  PublicKeyCredential?: unknown;
  credentials?: Pick<CredentialsContainer, 'create' | 'get'>;
}

interface PublicKeyCredentialStatics {
  parseCreationOptionsFromJSON?: (o: unknown) => PublicKeyCredentialCreationOptions;
  parseRequestOptionsFromJSON?: (o: unknown) => PublicKeyCredentialRequestOptions;
}

function defaultGlobals(): WebAuthnGlobals {
  const w = typeof window === 'undefined' ? undefined : window;
  return {
    isSecureContext: w?.isSecureContext,
    PublicKeyCredential: w ? (w as unknown as { PublicKeyCredential?: unknown }).PublicKeyCredential : undefined,
    credentials: typeof navigator === 'undefined' ? undefined : navigator.credentials,
  };
}

/** The browser's parser when it has one and it takes these options; else the manual decoder. */
function parsed<J, O>(native: ((o: J) => O) | undefined, manual: (o: J) => O, o: J): O {
  if (typeof native === 'function') {
    try {
      return native(o);
    } catch {
      // Some browsers refuse members they do not know (hints, newer extensions): decode by hand.
    }
  }
  return manual(o);
}

/**
 * The real browser adapter. `globals` defaults to window/navigator at call time, so a test can
 * also stub them.
 */
export function createBrowserWebAuthn(globals: () => WebAuthnGlobals = defaultGlobals): WebAuthnBrowser {
  const statics = () => (globals().PublicKeyCredential ?? {}) as PublicKeyCredentialStatics;
  const container = () => {
    const c = globals().credentials;
    if (!c) throw new CeremonyError('unsupported', 'navigator.credentials is missing');
    return c;
  };
  function supported(): boolean {
    const g = globals();
    return g.isSecureContext === true && typeof g.PublicKeyCredential === 'function' &&
      typeof g.credentials?.create === 'function' && typeof g.credentials?.get === 'function';
  }
  async function run(ceremony: () => Promise<Credential | null>): Promise<CredentialJSON> {
    if (!supported()) throw new CeremonyError('unsupported', 'this browser cannot use passkeys here');
    let cred: Credential | null;
    try {
      cred = await ceremony();
    } catch (err) {
      throw classifyCeremonyError(err);
    }
    if (!cred) throw new CeremonyError('cancelled', 'no credential was returned');
    try {
      return credentialToJSON(cred as unknown as BrowserCredential);
    } catch (err) {
      // An odd credential (a browser or extension quirk) is a failed step like any other.
      if (err instanceof CeremonyError) throw err;
      throw new CeremonyError('failed', `the credential could not be read: ${err instanceof Error ? err.message : String(err)}`);
    }
  }
  return {
    supported,
    create(options, signal) {
      return run(() => {
        const publicKey = parsed(statics().parseCreationOptionsFromJSON?.bind(statics()), decodeCreationOptions, options);
        return container().create({ publicKey, signal });
      });
    },
    get(options, signal) {
      return run(() => {
        const publicKey = parsed(statics().parseRequestOptionsFromJSON?.bind(statics()), decodeRequestOptions, options);
        return container().get({ publicKey, signal });
      });
    },
  };
}

/** A browser without passkeys (fixture mode, and the relay never asks). */
export const NO_WEBAUTHN: WebAuthnBrowser = {
  supported: () => false,
  create: () => Promise.reject(new CeremonyError('unsupported', 'passkeys are not available here')),
  get: () => Promise.reject(new CeremonyError('unsupported', 'passkeys are not available here')),
};
