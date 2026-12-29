import type { ApiErrorCode } from './wire';

export type { ApiErrorCode } from './wire';

/**
 * Typed failure of an API call. `status` is 0 when the request never got a response.
 * `code` comes from the ADR 0003 error envelope; an unknown code, a non-JSON error body and
 * a malformed 2xx body are all `internal_error`. Callers switch on `code`, never on `message`.
 */
export class ApiError extends Error {
  override readonly name = 'ApiError';
  constructor(
    readonly status: number,
    readonly path: string,
    message: string,
    readonly code: ApiErrorCode = 'internal_error',
    /** The offending query parameter, JSON field or source ID, when the server named one. */
    readonly field?: string,
    /** Seconds from the Retry-After header of a 429/503, when the server sent a valid one. */
    readonly retryAfterSec?: number,
    /**
     * The whole parsed error body, for the few answers that carry more than the envelope
     * (409 DeleteAccountConflict). Undefined for a non-JSON body.
     */
    readonly body?: unknown,
  ) {
    super(message);
  }

  /** True when no response arrived at all (offline, DNS, CORS, connection refused). */
  get isNetwork(): boolean {
    return this.status === 0;
  }
}

/**
 * A change may have gone through although no answer said so: the response was lost (network,
 * timeout), its 2xx body couldn't be read, or a proxy or the server failed after the write (5xx).
 * Refetch after it.
 */
export function changeOutcomeUnknown(err: unknown): boolean {
  return err instanceof ApiError && (err.isNetwork || err.status >= 500 || (err.status >= 200 && err.status < 300));
}

/** One-line, user-facing description of a failed API call: "Not a member (403)", "… (network)". */
export function describeApiError(err: unknown): string {
  if (err instanceof ApiError) return `${err.message} (${err.status || 'network'})`;
  if (err instanceof Error) return err.message;
  return String(err);
}

/**
 * Parses a Retry-After header (RFC 9110): delay-seconds or an HTTP-date. Returns whole seconds
 * (never negative), or undefined for a missing or malformed value.
 */
export function parseRetryAfter(header: string | null, now: number = Date.now()): number | undefined {
  if (header === null) return undefined;
  const v = header.trim();
  if (/^\d+$/.test(v)) return Number(v);
  // An HTTP-date names its month ("Fri, 11 Dec 2026 12:00:00 GMT"); Date.parse alone would also
  // take "-5" or "2026" as a year.
  if (!/[a-z]{3}/i.test(v)) return undefined;
  const at = Date.parse(v);
  if (Number.isNaN(at)) return undefined;
  return Math.max(0, Math.ceil((at - now) / 1000));
}
