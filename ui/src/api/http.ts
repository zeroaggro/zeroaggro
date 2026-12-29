import type { ZeroAggroClient } from './client';
import { endpoints } from './endpoints';
import { ApiError, parseRetryAfter } from './errors';
import { mapAccount, mapIssue, mapMetrics, mapNode, mapProject, mapRelaySink, mapSink, mapSource } from './map';
import {
  isWireIssuesResponse,
  isWireMeResponse,
  isWireMetricsResponse,
  isWireNodesResponse,
  isWireProjectsResponse,
  isWireRelaySinksResponse,
  isWireSinksResponse,
  isWireSourcesResponse,
  parseWireError,
} from './wire';

export type FetchLike = (input: string, init?: RequestInit) => Promise<Response>;

type Guard<T> = (body: unknown) => body is T;

/** A request that takes longer is aborted and fails as a network error (status 0). */
export const REQUEST_TIMEOUT_MS = 15_000;

/**
 * The account export's timeout: the cloud's ExportTimeout (5 min, cloud/internal/api/export.go)
 * plus a margin, so the server's own cut-off normally comes first.
 */
export const EXPORT_TIMEOUT_MS = 6 * 60_000;

/** AbortSignal.timeout where the browser has it (all current ones); otherwise no timeout. */
function timeoutSignal(ms: number): AbortSignal | undefined {
  return typeof AbortSignal !== 'undefined' && typeof AbortSignal.timeout === 'function' ? AbortSignal.timeout(ms) : undefined;
}

/** The request's signal: the timeout, and the caller's own abort when it passed one. */
function requestSignal(ms: number, external?: AbortSignal): AbortSignal | undefined {
  const timeout = timeoutSignal(ms);
  if (!external) return timeout;
  if (!timeout) return external;
  const both = new AbortController();
  const abort = (s: AbortSignal) => both.abort(s.reason);
  for (const s of [timeout, external]) {
    if (s.aborted) abort(s);
    else s.addEventListener('abort', () => abort(s), { once: true });
  }
  return both.signal;
}

/** Thrown for a capability the read API does not have; queries are gated so it never happens in the UI. */
function unsupported(what: string): Promise<never> {
  return Promise.reject(new ApiError(0, `unsupported:${what}`, `${what} is not part of the read API`, 'not_found'));
}

/** The read client's link to the browser session (state/session.ts); absent in tests that need none. */
export interface AuthSignal {
  /** The current session generation; it changes on every login and every drop to the login view. */
  generation(): number;
  /**
   * A read started under `generation` got 401 (session expired, revoked or the admin token
   * rotated). A stale generation is ignored, so an old request cannot end a newer session.
   */
  unauthorized(generation: number): void;
}

export interface HttpClientOptions {
  /** Origin (and optional prefix) of the API, e.g. "https://app.zeroaggro.com". Empty = same origin. */
  baseUrl?: string;
  fetch?: FetchLike;
  auth?: AuthSignal;
}

export interface CallInit {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';
  /**
   * JSON request body; sent with Content-Type: application/json (the ADR CSRF rule, else 415).
   * A POST, PUT, PATCH or DELETE without one sends `{}`: the rule holds for every state change.
   */
  json?: unknown;
  /**
   * How a 2xx body is read: parsed as JSON (default), or kept as a Blob for a download (the
   * account export). An error body is always read as the JSON envelope.
   */
  read?: 'json' | 'blob';
  /** Overrides REQUEST_TIMEOUT_MS (the account export takes EXPORT_TIMEOUT_MS). */
  timeoutMs?: number;
  /** Aborts the request early, e.g. when the page that started it unmounts. */
  signal?: AbortSignal;
}

export interface CallResult {
  status: number;
  /** The parsed JSON body; `parsed` is false for an empty (204) or non-JSON body, or a blob read. */
  body: unknown;
  parsed: boolean;
  /** The 2xx body of a `read: 'blob'` call. */
  blob?: Blob;
  headers: Headers;
}

/**
 * The single HTTP core: same-origin cookies only (never a token in JS), JSON in and out, and a
 * timeout. A failed request or a non-2xx answer throws an ApiError carrying the envelope code and
 * Retry-After.
 */
export function createCaller(options: Pick<HttpClientOptions, 'baseUrl' | 'fetch'> = {}) {
  const base = (options.baseUrl ?? '').replace(/\/+$/, '');
  const doFetch: FetchLike = options.fetch ?? ((input, init) => globalThis.fetch(input, init));

  return async function call(path: string, init: CallInit = {}): Promise<CallResult> {
    const method = init.method ?? 'GET';
    const json = init.json === undefined && method !== 'GET' ? {} : init.json;
    const headers: Record<string, string> = { Accept: 'application/json' };
    if (json !== undefined) headers['Content-Type'] = 'application/json';
    let res: Response;
    try {
      res = await doFetch(base + path, {
        method,
        headers,
        body: json === undefined ? undefined : JSON.stringify(json),
        credentials: 'same-origin',
        signal: requestSignal(init.timeoutMs ?? REQUEST_TIMEOUT_MS, init.signal),
      });
    } catch (err) {
      throw networkError(path, err);
    }
    if (res.ok && init.read === 'blob') {
      let blob: Blob;
      try {
        blob = await res.blob();
      } catch (err) {
        // The stream broke off (the server aborts an export that fails mid-way).
        throw networkError(path, err);
      }
      return { status: res.status, body: undefined, parsed: false, blob, headers: res.headers };
    }
    let body: unknown;
    let parsed = true;
    try {
      body = await res.json();
    } catch {
      parsed = false;
    }
    if (!res.ok) {
      const e = parsed ? parseWireError(body) : null;
      // An unknown code or a non-JSON / non-envelope error body is internal_error (ADR Errors).
      throw new ApiError(
        res.status,
        path,
        e?.message || `HTTP ${res.status} for ${path}`,
        e?.code ?? 'internal_error',
        e?.field,
        parseRetryAfter(res.headers.get('Retry-After')),
        parsed ? body : undefined,
      );
    }
    return { status: res.status, body, parsed, headers: res.headers };
  };
}

function networkError(path: string, err: unknown): ApiError {
  return new ApiError(0, path, `Network error: ${err instanceof Error ? err.message : String(err)}`);
}

/**
 * createCaller for requests of the signed-in session: a 401 is reported to `options.auth` under
 * the session generation the request started in, then thrown like any other failure.
 */
export function createSessionCaller(options: HttpClientOptions = {}) {
  const call = createCaller(options);
  const auth = options.auth;
  return async function sessionCall(path: string, init: CallInit = {}): Promise<CallResult> {
    const generation = auth?.generation() ?? 0;
    try {
      return await call(path, init);
    } catch (err) {
      if (auth && err instanceof ApiError && err.status === 401) auth.unauthorized(generation);
      throw err;
    }
  };
}

/** The validated 2xx body of `r`, or an ApiError for a non-JSON or unexpected one. */
export function checkedBody<T>(r: CallResult, path: string, guard: Guard<T>): T {
  if (!r.parsed) throw new ApiError(r.status, path, `Invalid JSON from ${path}`);
  if (!guard(r.body)) throw new ApiError(r.status, path, 'Unexpected response shape');
  return r.body;
}

/**
 * checkedBody for a parser that also normalizes (Go's null lists): `parse` returns the view's
 * value, or undefined for a malformed body.
 */
export function parsedBody<T>(r: CallResult, path: string, parse: (body: unknown) => T | undefined): T {
  if (!r.parsed) throw new ApiError(r.status, path, `Invalid JSON from ${path}`);
  const v = parse(r.body);
  if (v === undefined) throw new ApiError(r.status, path, 'Unexpected response shape');
  return v;
}

/**
 * The read-API adapter (docs/adr/0003-read-api.md). Every 2xx body is validated item by item
 * (wire.ts) and mapped to view models (map.ts). A 401 is reported to `options.auth`.
 */
export function createHttpClient(options: HttpClientOptions = {}): ZeroAggroClient {
  const call = createSessionCaller(options);
  const get = async <T>(path: string, guard: Guard<T>): Promise<T> => checkedBody(await call(path), path, guard);

  return {
    listProjects: async () => (await get(endpoints.projects(), isWireProjectsResponse)).projects.map(mapProject),
    listIssues: async (projectId, status) =>
      (await get(endpoints.issues(projectId, status), isWireIssuesResponse)).issues.map(mapIssue),
    listNodes: async (projectId) => (await get(endpoints.nodes(projectId), isWireNodesResponse)).nodes.map(mapNode),
    getNodeMetrics: async (projectId, nodeId, window) =>
      mapMetrics(await get(endpoints.nodeMetrics(projectId, nodeId, window), isWireMetricsResponse)),
    listSources: async (projectId) =>
      (await get(endpoints.sources(projectId), isWireSourcesResponse)).sources.map((s) => mapSource(s, projectId)),
    // One path, two bodies: capabilities.sinks (cloud) and capabilities.relaySinks pick the call.
    listSinks: async (projectId) => (await get(endpoints.sinks(projectId), isWireSinksResponse)).map((s) => mapSink(s, projectId)),
    listRelaySinks: async (projectId) => (await get(endpoints.sinks(projectId), isWireRelaySinksResponse)).map((s) => mapRelaySink(s, projectId)),
    getConnectionStatus: () => unsupported('Connection status'),
    getAccount: async () => mapAccount(await get(endpoints.me(), isWireMeResponse)),
  };
}
