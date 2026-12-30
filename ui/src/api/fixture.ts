/**
 * Fixture adapter: serves the approved mockup's demo data behind the ZeroAggroClient interface.
 * Loaded only via dynamic import from ./index.ts, so http builds never bundle it.
 */
import type { AuthClient } from './auth';
import { createUnavailablePasskeyClient } from './passkeys';
import type { ApiContext, DemoControls, ZeroAggroClient } from './client';
import type { SinksClient } from './sinks';
import type { ConnectionMode, ConnectionStatus, Issue, IssueStatus, NewSinkInput, Node, Sink, SinkPatch, Source } from './types';
import { FIXTURE_NOW, at } from './fixtures/clock';
import { NODES, OPEN_ISSUES, PROJECTS, RESOLVED_ISSUES, SINKS, SOURCES } from './fixtures/demoData';
import { fixtureMetrics } from './fixtures/series';
import { createFixtureAgentsClient, firstHeartbeat } from './fixtures/agents';
import { createFixtureAnalyticsClient } from './fixtures/analytics';
import { createFixtureBoardClient } from './fixtures/board';
import { ApiError } from './errors';
import { createUnsupportedProjectsClient } from './projects';
import { createUnsupportedTeamClient } from './team';
import { DEFAULT_CLOUD_URL } from '../config/env';

/** Structured clone so callers can never mutate the fixture tables. */
const copy = <T>(v: T): T => JSON.parse(JSON.stringify(v)) as T;

export interface FixtureOptions {
  /** Start with every issue resolved (the mockup's "Simulate All Clear"). */
  allClear?: boolean;
  connection?: ConnectionMode;
}

export function createFixtureApi(options: FixtureOptions = {}): ApiContext {
  let allClear = options.allClear ?? false;
  let connection: ConnectionMode = options.connection ?? 'cloud';
  // Per instance, so the demo's sink and device edits never leak into another fixture (or test).
  const sinkTable: Record<string, Sink[]> = copy(SINKS);
  const nodeTable: Record<string, Node[]> = copy(NODES);
  const sourceTable: Record<string, Source[]> = copy(SOURCES);
  const issueTable: Record<string, Issue[]> = copy(OPEN_ISSUES);

  const known = (projectId: string, path: string) => {
    if (!PROJECTS.some((p) => p.id === projectId)) throw new ApiError(404, path, `Unknown project ${projectId}`);
  };

  function issues(projectId: string): Issue[] {
    const open = issueTable[projectId] ?? [];
    const resolved = RESOLVED_ISSUES[projectId] ?? [];
    if (!allClear) return [...open, ...resolved];
    const now = new Date(FIXTURE_NOW).toISOString();
    const justResolved = open.map((i) => ({ ...i, status: 'resolved' as const, resolved_at: now, last_seen_at: now }));
    return [...justResolved, ...resolved];
  }

  const client: ZeroAggroClient = {
    async listProjects() {
      return PROJECTS.map((p) => ({
        ...copy(p),
        node_count: nodeTable[p.id]?.length ?? 0,
        source_count: sourceTable[p.id]?.length ?? 0,
      }));
    },
    async listIssues(projectId, status?: IssueStatus) {
      known(projectId, `fixture:issues/${projectId}`);
      const all = issues(projectId);
      return copy(status ? all.filter((i) => i.status === status) : all);
    },
    async listNodes(projectId) {
      known(projectId, `fixture:nodes/${projectId}`);
      return copy(nodeTable[projectId] ?? []);
    },
    async getNodeMetrics(projectId, nodeId, window) {
      const path = `fixture:metrics/${projectId}/${nodeId}`;
      known(projectId, path);
      const node = (nodeTable[projectId] ?? []).find((n) => n.id === nodeId);
      if (!node) throw new ApiError(404, path, `Unknown node ${nodeId}`);
      const metrics = fixtureMetrics(nodeId, window, node.latest);
      return node.status === 'never_seen' ? { ...metrics, series: [] } : metrics;
    },
    async listSources(projectId) {
      known(projectId, `fixture:sources/${projectId}`);
      return copy(sourceTable[projectId] ?? []);
    },
    async listSinks(projectId) {
      known(projectId, `fixture:sinks/${projectId}`);
      return copy(sinkTable[projectId] ?? []);
    },
    // The demo is a cloud (capabilities.relaySinks is false), so this never runs.
    listRelaySinks: (projectId) => Promise.reject(new ApiError(0, `fixture:sinks/${projectId}`, 'The demo has no relay sinks', 'not_found')),
    async getConnectionStatus(): Promise<ConnectionStatus> {
      return {
        mode: connection,
        region: 'Falkenstein',
        relay_url: 'http://192.168.1.50:8080',
        cached_at: connection === 'cloud' ? null : at(0, '20:40'),
      };
    },
    async getAccount() {
      throw new ApiError(0, 'fixture:account', 'The demo has no accounts', 'not_found');
    },
  };

  const board = createFixtureBoardClient({
    known,
    nodes: (id) => nodeTable[id] ?? [],
    openIssues: (id) => issues(id).filter((i) => i.status === 'open'),
    apps: (id) => analytics.boardApps(id),
  });
  const analytics = createFixtureAnalyticsClient(known, () => FIXTURE_NOW, board.addStarterCard);

  const demo: DemoControls = {
    setAllClear: (on) => { allClear = on; },
    isAllClear: () => allClear,
    setConnectionMode: (mode) => { connection = mode; },
    simulateHeartbeat: (projectId, nodeId) => {
      const node = nodeTable[projectId]?.find((n) => n.id === nodeId);
      if (node) firstHeartbeat(node, sourceTable[projectId] ??= [], board.addStarterCard);
    },
  };

  return {
    mode: 'fixture',
    client,
    capabilities: { sinks: true, relaySinks: false, sinkTypes: FIXTURE_SINK_TYPES, connectionEndpoint: true, account: false, analytics: true, passkeys: false, passwordlessSignup: false },
    cloudUrl: DEFAULT_CLOUD_URL,
    session: null,
    now: () => FIXTURE_NOW,
    demo,
    auth: createFixtureAuthClient(),
    projects: createUnsupportedProjectsClient(),
    team: createUnsupportedTeamClient(),
    agents: createFixtureAgentsClient(nodeTable, sourceTable, issueTable, known, board.addStarterCard),
    sinks: createFixtureSinksClient(sinkTable, (id, path) => known(id, path), () => FIXTURE_NOW),
    analytics,
    board,
    // The demo offers no passkeys (capabilities.passkeys is false).
    passkeys: createUnavailablePasskeyClient(),
  };
}

/** The types the demo "server" can create, as the cloud's sink registry lists them. */
export const FIXTURE_SINK_TYPES: readonly string[] = ['email', 'telegram', 'webhook'];

const B32 = 'abcdefghijklmnopqrstuvwxyz234567';
const B64URL = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';
function randomString(n: number, alphabet: string): string {
  const bytes = new Uint8Array(n);
  globalThis.crypto.getRandomValues(bytes);
  return [...bytes].map((b) => alphabet[b % alphabet.length]).join('');
}
const redact = (secret: string) => `••••${secret.slice(-4)}`;
const invalid = (path: string, message: string) => new ApiError(400, path, `invalid input: ${message}`, 'invalid_request');
/** The few literal private hosts the cloud's SSRF policy refuses without DNS, for the demo's error. */
const PRIVATE_HOST = /^(localhost|127\.|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|169\.254\.)|\.(local|lan|internal)$/i;

/**
 * The demo's sinks API: answers like the cloud for the inputs the demo needs (https only, private
 * hosts refused, the 10 tests per hour) and keeps changes in memory until the page reloads.
 */
export function createFixtureSinksClient(table: Record<string, Sink[]>, known: (projectId: string, path: string) => void, now: () => number): SinksClient {
  const tests = new Map<string, number>();
  const list = (projectId: string) => (table[projectId] ??= []);
  const find = (projectId: string, sinkId: string, path: string) => {
    known(projectId, path);
    const s = list(projectId).find((x) => x.id === sinkId);
    if (!s) throw new ApiError(404, path, 'not found', 'not_found');
    return s;
  };
  const checkUrl = (path: string, url: string) => {
    if (!/^https:\/\//i.test(url)) throw invalid(path, 'webhook: URL must use https');
    let host = '';
    try {
      host = new URL(url).hostname;
    } catch {
      throw invalid(path, 'webhook: URL does not parse');
    }
    if (PRIVATE_HOST.test(host)) throw invalid(path, `webhook.url: host ${host} is a private address`);
  };

  return {
    async getSink(projectId, sinkId) {
      return copy(find(projectId, sinkId, `fixture:sinks/${sinkId}`));
    },
    async createSink(projectId, input: NewSinkInput) {
      const path = `fixture:sinks/${projectId}`;
      known(projectId, path);
      let secret: string | null = null;
      const base = {
        project_id: projectId, type: input.type, name: input.name.trim(), route_tags: [...input.route_tags].sort(), enabled: input.enabled ?? true,
        min_severity: input.min_severity, created_at: new Date(now()).toISOString(), telegram: null, webhook: null, email: null, ntfy: null, gotify: null, pushover: null,
        status: { last_delivered_at: null, last_error: null, held_until: null },
      };
      let created: Sink;
      if (input.type === 'telegram' && input.telegram) {
        const id = `telegram:${input.telegram.chat_id}`;
        if (list(projectId).some((x) => x.id === id)) throw new ApiError(409, path, `sink ${id} already exists`, 'conflict');
        created = { ...base, id, telegram: { chat_id: input.telegram.chat_id, bot_token: redact(input.telegram.bot_token) } };
      } else if (input.type === 'webhook' && input.webhook) {
        checkUrl(path, input.webhook.url);
        secret = `whsec_${randomString(43, B64URL)}`;
        created = { ...base, id: `webhook:${randomString(26, B32)}`, webhook: { url: input.webhook.url, secret: redact(secret) } };
      } else if (input.type === 'email' && input.email) {
        const e = input.email;
        if (e.transport === 'cloud' && !e.members?.length) throw invalid(path, 'email.members must name at least one project member');
        if (e.transport === 'smtp' && !e.to?.length) throw invalid(path, 'email.to: at least one recipient is required');
        const smtp = e.smtp
          ? { host: e.smtp.host, port: e.smtp.port, tls: e.smtp.tls, username: e.smtp.username ?? '', password_set: !!e.smtp.password, from: e.smtp.from }
          : null;
        created = { ...base, id: `email:${randomString(26, B32)}`, email: { transport: e.transport, members: [...(e.members ?? [])], to: [...(e.to ?? [])], smtp } };
      } else {
        throw invalid(path, `type ${JSON.stringify(input.type)} is not supported`);
      }
      list(projectId).push(created);
      list(projectId).sort((a, b) => (a.id < b.id ? -1 : 1));
      return { sink: copy(created), secret };
    },
    async updateSink(projectId, sinkId, patch: SinkPatch) {
      const path = `fixture:sinks/${sinkId}`;
      const s = find(projectId, sinkId, path);
      if (patch.min_severity !== undefined && !['info', 'warn', 'critical'].includes(patch.min_severity)) {
        throw invalid(path, 'min_severity must be one of "info", "warn", "critical"');
      }
      if (patch.webhook?.url !== undefined) checkUrl(path, patch.webhook.url);
      if (patch.name !== undefined) s.name = patch.name.trim();
      if (patch.route_tags) s.route_tags = [...patch.route_tags].sort();
      if (patch.enabled !== undefined) s.enabled = patch.enabled;
      if (patch.min_severity) s.min_severity = patch.min_severity;
      if (patch.webhook && s.webhook) s.webhook.url = patch.webhook.url;
      if (patch.telegram?.bot_token && s.telegram) {
        s.telegram.bot_token = redact(patch.telegram.bot_token);
        if (s.status.last_error?.kind === 'auth_failed') s.status = { ...s.status, last_error: null };
      }
      if (patch.email && s.email) {
        const e = patch.email;
        if (e.transport && e.transport !== s.email.transport) s.email = { transport: e.transport, members: [], to: [], smtp: null };
        if (e.members) s.email.members = [...e.members];
        if (e.to) s.email.to = [...e.to];
        if (e.smtp) {
          const cur = s.email.smtp ?? { host: '', port: 587, tls: 'starttls', username: '', password_set: false, from: '' };
          const next = { ...cur, ...Object.fromEntries(Object.entries(e.smtp).filter(([k, v]) => v !== undefined && k !== 'password')) };
          const moved = next.host !== cur.host || next.port !== cur.port || next.username !== cur.username;
          if (e.smtp.password) next.password_set = true;
          else if (cur.password_set && moved) {
            throw invalid(path, 'email.smtp.password must be sent again when smtp.host, smtp.port or smtp.username changes');
          }
          if (next.username === '') next.password_set = false;
          s.email.smtp = next;
        }
      }
      return copy(s);
    },
    async deleteSink(projectId, sinkId) {
      const path = `fixture:sinks/${sinkId}`;
      find(projectId, sinkId, path);
      table[projectId] = list(projectId).filter((x) => x.id !== sinkId);
    },
    async testSink(projectId, sinkId) {
      const path = `fixture:sinks/${sinkId}/test`;
      const s = find(projectId, sinkId, path);
      const n = tests.get(sinkId) ?? 0;
      if (n >= 10) throw new ApiError(429, path, 'too many sink tests, retry later', 'rate_limited', undefined, 1260);
      tests.set(sinkId, n + 1);
      const at = new Date(now()).toISOString();
      const held = s.status.held_until && Date.parse(s.status.held_until) > now() ? s.status.held_until : null;
      if (held) return { result: 'rate_limited' as const, at, held_until: held };
      // The demo answers with the sink's last failure, so its test shows what is wrong.
      const result = s.status.last_error?.kind ?? 'ok';
      if (result === 'ok') s.status = { ...s.status, last_delivered_at: at };
      return { result, at, held_until: null };
    },
    async rotateSecret(projectId, sinkId) {
      const path = `fixture:sinks/${sinkId}/rotate-secret`;
      const s = find(projectId, sinkId, path);
      if (!s.webhook) throw invalid(path, `sink ${JSON.stringify(sinkId)} is a ${s.type} sink; only webhook sinks have a signing secret`);
      const secret = `whsec_${randomString(43, B64URL)}`;
      s.webhook.secret = redact(secret);
      return { sink: copy(s), secret };
    },
  };
}

/** Demo token that the fixture's reset refuses, to show the "link no longer works" screen. */
export const FIXTURE_DEAD_RESET_TOKEN = 'za_r_expired';
/** Demo current password that the fixture's change refuses (wrong current password). */
export const FIXTURE_WRONG_PASSWORD = 'wrong-password';

/**
 * The demo's account endpoints: a signed-in cloud account. Nothing is stored; the reset and
 * change answer like the cloud for the two demo inputs above and succeed otherwise.
 */
export function createFixtureAuthClient(): AuthClient {
  return {
    serverInfo: async () => ({ kind: 'cloud', login: 'password', apiVersion: 1, sinkTypes: [...FIXTURE_SINK_TYPES], analytics: true, passkeys: false, passwordlessSignup: false }),
    me: async () => true,
    login: async () => {},
    logout: async () => {},
    // The demo is signed in already: sign-up, its confirmation and the resend just succeed.
    async register() {},
    async registerWithPasskey() {},
    async resendVerification() {},
    async verifyEmail() {},
    // The sign-up screens never show in the demo (it is signed in), so no invite link reaches it.
    inspectInvite: () => noAccount('invite'),
    signUpWithInvite: () => noAccount('invite'),
    async forgotPassword() {},
    async resetPassword(token) {
      if (token === FIXTURE_DEAD_RESET_TOKEN) throw new ApiError(401, 'fixture:reset-password', 'invalid or expired reset token', 'unauthorized');
    },
    async changePassword(current) {
      if (current === FIXTURE_WRONG_PASSWORD) throw new ApiError(400, 'fixture:change-password', 'wrong password', 'invalid_request', 'current_password');
    },
    // The demo has no Account page (capabilities.account is false), so these never run.
    exportAccount: () => noAccount('export'),
    deletionPreview: () => noAccount('deletion'),
    deleteAccount: () => noAccount('delete'),
  };
}

function noAccount(what: string): Promise<never> {
  return Promise.reject(new ApiError(0, `fixture:${what}`, 'The demo has no accounts', 'not_found'));
}
