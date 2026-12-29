/**
 * Browser-session endpoints (docs/adr/0003-read-api.md, "Browser sessions"). The session lives in
 * the HttpOnly session cookie (`__Host-za_session` on the cloud, `za_session` on the relay): this
 * module never sees, returns or stores it, and credentials pass straight from the login form into
 * one request body.
 */
import { endpoints } from './endpoints';
import { ApiError } from './errors';
import { EXPORT_TIMEOUT_MS, createCaller, parsedBody, type HttpClientOptions } from './http';
import { mapDeletionPreview, mapInviteInfo, mapSharedProject } from './map';
import { toWireProof, type PasskeyProof } from './passkeys';
import type { AccountDeletionPreview, AccountExportFile, InviteInfo, SharedProject } from './types';
import {
  isWireAccountDeletionPreview,
  isWireDeleteAccountConflict,
  isWireInviteInfo,
  isWireServerInfo,
  type WireDeleteAccountRequest,
  type WireLoginMethod,
  type WireServerKind,
} from './wire';

export type ServerKind = WireServerKind;
export type LoginMethod = WireLoginMethod;

/** GET /api/v1/server: which receiver serves the SPA and which login form it takes. */
export interface ServerInfo {
  kind: ServerKind;
  login: LoginMethod;
  apiVersion: number;
  /** The sink types this server can create over its API (cloud); empty for the relay. */
  sinkTypes: string[];
  /** The server has the analytics dashboard API (cloud, ADR 0015); false for the relay. */
  analytics: boolean;
  /** The server offers passkey sign-in, management and recovery (cloud, ADR 0016); false for the relay. */
  passkeys: boolean;
  /** Accounts may be passkey-only: passkey sign-up and removing the password are open (ADR 0016). */
  passwordlessSignup: boolean;
}

/** DELETE /api/v1/me's input: confirmed by the current password or a fresh passkey proof. */
export type DeleteAccountInput = {
  /** The account's email as typed; the server trims it and ignores case. */
  confirmEmail: string;
  /**
   * The shared projects (owned, other members, no other owner) the user was shown and agreed to
   * delete for everyone. Unless they are exactly the ones the server finds, it refuses with
   * AccountDeletionConflict and deletes nothing.
   */
  confirmedSharedIds: readonly string[];
} & ({ currentPassword: string; passkey?: never } | { passkey: PasskeyProof; currentPassword?: never });

/**
 * DELETE /api/v1/me refused with 409: the shared projects are not the confirmed ones.
 * `sharedProjects` are the current ones, possibly none.
 */
export class AccountDeletionConflict extends ApiError {
  constructor(
    err: ApiError,
    readonly sharedProjects: SharedProject[],
  ) {
    super(err.status, err.path, err.message, err.code, err.field, err.retryAfterSec, err.body);
  }
}

/** POST /auth/verify-email (cloud, ADR 0005): the mailed token plus the sign-up credentials. */
export interface EmailVerification {
  email: string;
  password: string;
  token: string;
}

/** The login form's input, one variant per ServerInfo.login. */
export type Credentials =
  | { method: 'admin_token'; adminToken: string }
  | { method: 'password'; email: string; password: string };

export interface AuthClient {
  serverInfo(): Promise<ServerInfo>;
  /** True while the cookie (or a bearer) is valid; false on 401. Other failures throw. */
  me(): Promise<boolean>;
  /** Resolves on 2xx; a wrong credential throws ApiError 401, the rate limit ApiError 429. */
  login(credentials: Credentials): Promise<void>;
  /** Ends the server-side session and expires the cookie. A 401 (already gone) also succeeds. */
  logout(): Promise<void>;
  /**
   * Cloud sign-up (ADR 0005). Resolves on the 202 every accepted request gets, whether or not the
   * email is taken; 400 bad input, 403 sign-up closed, 429 rate limited.
   */
  register(email: string, password: string): Promise<void>;
  /**
   * Cloud passkey sign-up (ADR 0016): the same 202 as register, and the mailed link creates the
   * passkey. 403 while the server's rollout gate keeps passkey-only accounts closed.
   */
  registerWithPasskey(email: string): Promise<void>;
  /**
   * Cloud, no session (#244): what the mailed invite token signs up. Writes nothing. Every
   * malformed, unknown, expired, used or replaced token is one 400 invalid_request on `token`;
   * 429 (Retry-After).
   */
  inspectInvite(token: string, signal?: AbortSignal): Promise<InviteInfo>;
  /**
   * Cloud, no session (#244): signs the invited address up with `password` and signs in (session
   * cookie); no verification mail, the token proved the mailbox. 400 on `token` for a dead
   * token, 400 for a password the policy refuses, 409 when the address has an account, 429.
   */
  signUpWithInvite(token: string, password: string): Promise<void>;
  /** Mails a new verification link if the email needs one; resolves on the same 202 either way. */
  resendVerification(email: string): Promise<void>;
  /** Confirms the email and sets the session cookie like a login; every refusal is one 401. */
  verifyEmail(input: EmailVerification): Promise<void>;
  /**
   * Cloud only (ADR 0005). Resolves on the 202 every accepted request gets, whether or not the
   * email has an account; 400 for a malformed email, 429 (Retry-After) on the mail limit.
   */
  forgotPassword(email: string): Promise<void>;
  /**
   * Cloud only. Redeems the mailed reset token: resolves on 204 and leaves the user signed out
   * everywhere (no session; they sign in afterwards). Every bad, expired or used token is the
   * same 401; 400 for a password the policy refuses; 429 (Retry-After).
   */
  resetPassword(token: string, password: string): Promise<void>;
  /**
   * Cloud only, verified session. Resolves on 204; the server ends every other session and sets
   * a new session cookie here. A wrong current password is 400 invalid_request with field
   * `current_password` (not 401: the session is fine); 400 for a refused new password; 429.
   */
  changePassword(currentPassword: string, newPassword: string): Promise<void>;
  /**
   * Cloud only, any session (unverified too). The account's data as one JSON file. 429
   * rate_limited (Retry-After) when the hourly budget is spent; 503 unavailable (Retry-After)
   * when every export slot is busy. The download may take up to EXPORT_TIMEOUT_MS; `signal`
   * aborts it early (status 0).
   */
  exportAccount(signal?: AbortSignal): Promise<AccountExportFile>;
  /** Cloud only, verified session (else 403 email_unverified): what deleting would do now. */
  deletionPreview(): Promise<AccountDeletionPreview>;
  /**
   * Cloud only, verified session. Resolves on 204: the account is gone and the server expired
   * the cookies. 400 on `confirm_email`, `current_password` or `passkey` (a refused factor counts
   * against the login limiter); AccountDeletionConflict (409) for shared projects; 429 and 503 with
   * Retry-After (503: nothing was deleted).
   */
  deleteAccount(input: DeleteAccountInput): Promise<void>;
}

/** The plain filename of a Content-Disposition header, or null when there is none or it is unsafe. */
export function dispositionFilename(header: string | null): string | null {
  const m = header ? /filename\s*=\s*(?:"([^"]*)"|([^;\s]+))/i.exec(header) : null;
  const name = m ? (m[1] ?? m[2] ?? '') : '';
  return /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(name) ? name : null;
}

/** The exact login body each receiver takes: relay `{admin_token}`, cloud `{email, password}`. */
export function loginBody(c: Credentials): Record<string, string> {
  return c.method === 'admin_token' ? { admin_token: c.adminToken } : { email: c.email, password: c.password };
}

export function createAuthClient(options: Pick<HttpClientOptions, 'baseUrl' | 'fetch'> = {}): AuthClient {
  const call = createCaller(options);
  const isUnauthorized = (err: unknown) => err instanceof ApiError && err.status === 401;

  return {
    async serverInfo() {
      const path = endpoints.server();
      const r = await call(path);
      if (!r.parsed || !isWireServerInfo(r.body)) throw new ApiError(r.status, path, 'Unexpected server info');
      const b = r.body;
      return {
        kind: b.kind,
        login: b.login,
        apiVersion: b.api_version,
        sinkTypes: [...(b.sink_types ?? [])],
        analytics: b.analytics === true,
        // Only a cloud that says so; a relay never offers accounts at all.
        passkeys: b.kind === 'cloud' && b.passkeys === true,
        passwordlessSignup: b.kind === 'cloud' && b.passkeys === true && b.passwordless_signup === true,
      };
    },
    async me() {
      try {
        await call(endpoints.me());
        return true;
      } catch (err) {
        if (isUnauthorized(err)) return false;
        throw err;
      }
    },
    async login(credentials) {
      await call(endpoints.login(), { method: 'POST', json: loginBody(credentials) });
    },
    async logout() {
      try {
        await call(endpoints.logout(), { method: 'POST', json: {} });
      } catch (err) {
        if (!isUnauthorized(err)) throw err;
      }
    },
    async register(email, password) {
      await call(endpoints.register(), { method: 'POST', json: { email, password } });
    },
    async registerWithPasskey(email) {
      await call(endpoints.register(), { method: 'POST', json: { email, method: 'passkey' } });
    },
    async inspectInvite(token, signal) {
      const path = endpoints.inviteInspect();
      const r = await call(path, { method: 'POST', json: { token }, signal });
      return parsedBody(r, path, (v) => (isWireInviteInfo(v) ? mapInviteInfo(v) : undefined));
    },
    async signUpWithInvite(token, password) {
      await call(endpoints.invitePassword(), { method: 'POST', json: { token, password } });
    },
    async resendVerification(email) {
      await call(endpoints.resendVerification(), { method: 'POST', json: { email } });
    },
    async verifyEmail({ email, password, token }) {
      await call(endpoints.verifyEmail(), { method: 'POST', json: { email, password, token } });
    },
    async forgotPassword(email) {
      await call(endpoints.forgotPassword(), { method: 'POST', json: { email } });
    },
    async resetPassword(token, password) {
      await call(endpoints.resetPassword(), { method: 'POST', json: { token, password } });
    },
    async changePassword(currentPassword, newPassword) {
      await call(endpoints.changePassword(), {
        method: 'POST',
        json: { current_password: currentPassword, new_password: newPassword },
      });
    },
    async exportAccount(signal) {
      const r = await call(endpoints.meExport(), { read: 'blob', timeoutMs: EXPORT_TIMEOUT_MS, signal });
      if (!r.blob) throw new ApiError(r.status, endpoints.meExport(), 'Empty export');
      return { blob: r.blob, filename: dispositionFilename(r.headers.get('Content-Disposition')) };
    },
    async deletionPreview() {
      const path = endpoints.meDeletion();
      const r = await call(path);
      if (!r.parsed || !isWireAccountDeletionPreview(r.body)) throw new ApiError(r.status, path, 'Unexpected response shape');
      return mapDeletionPreview(r.body);
    },
    async deleteAccount(input) {
      const body: WireDeleteAccountRequest = {
        confirm_email: input.confirmEmail,
        delete_shared_project_ids: [...input.confirmedSharedIds],
        ...(input.passkey ? { passkey: toWireProof(input.passkey) } : { current_password: input.currentPassword }),
      };
      try {
        await call(endpoints.me(), { method: 'DELETE', json: body });
      } catch (err) {
        if (err instanceof ApiError && err.status === 409 && isWireDeleteAccountConflict(err.body)) {
          throw new AccountDeletionConflict(err, err.body.shared_projects.map(mapSharedProject));
        }
        throw err;
      }
    },
  };
}
