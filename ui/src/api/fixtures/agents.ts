/** The demo's devices API: changes the fixture's own node and source tables until the page reloads. */
import type { AgentsClient } from '../agents';
import { ApiError } from '../errors';
import { FIXTURE_NOW } from './clock';
import type { FixtureBoard } from './board';
import { latestVitals } from './series';
import type { Agent, Issue, Node, Source } from '../types';
import { nameFault } from '../../domain/names';

/** Devices one demo project may have (the free plan's limit). */
export const FIXTURE_MAX_DEVICES = 5;

const TOKEN_CHARS = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';
function randomToken(n: number): string {
  const bytes = new Uint8Array(n);
  globalThis.crypto.getRandomValues(bytes);
  return [...bytes].map((b) => TOKEN_CHARS[b % TOKEN_CHARS.length]).join('');
}

const toAgent = (n: Node): Agent => ({
  id: n.id,
  name: n.name,
  kind: n.role,
  status: n.status === 'never_seen' ? 'pending' : n.status === 'missing' ? 'offline' : 'online',
  last_seen_at: n.last_seen_at,
});

/** What a new demo device reports with its first heartbeat. */
export function firstHeartbeat(n: Node, sources: Source[], addStarterCard: FixtureBoard['addStarterCard']): void {
  if (n.status !== 'never_seen') return;
  const now = new Date(FIXTURE_NOW).toISOString();
  const relay = n.role === 'relay';
  const interval = relay ? 60 : 30;
  const rule = `every ${interval}s · critical after 3 missed`;
  const source = (id: string, type: Source['type'], name: string, description: string): Source => ({
    id, project_id: n.project_id, agent_id: n.id, type, name, description, runs_on: `${n.role} on ${n.name}`, interval, route_tags: [], enabled: true,
    receiver_owned: type === 'heartbeat', auto_claimed: null, created_at: now, local_only: false, loopback_allowlist: false,
  });
  const own = [source(`${n.id}/dms`, 'heartbeat', `${n.name} heartbeat`, 'Dead-Man’s-Switch · created by the receiver')];
  if (!relay) own.push(source(`${n.id}/system`, 'agent', `${n.name} · system health`, 'CPU, RAM, disks'));
  sources.push(...own);
  Object.assign(n, {
    status: 'ok', interval_sec: interval, last_seen_at: now, kind: 'Linux amd64', agent_version: 'v0.3.2', sources: own.map((s) => s.id),
    heartbeats: [{ name: relay ? 'Relay → Cloud heartbeat' : 'Agent heartbeat', rule, state: 'ok', last_seen_at: now, next_due_at: null, history: null }],
  } satisfies Partial<Node>);
  if (relay) {
    n.collectors = [{ kind: 'imap', total: 2, ok: 2, failing: 0 }, { kind: 'homeassistant', total: 1, ok: 1, failing: 0 }];
  } else {
    n.summary = 'CPU 4% · RAM 22%';
    n.latest = latestVitals(n.id, own[1]!.id, now, 4, 22);
    addStarterCard(n.project_id, { kind: 'vitals', node: n, sourceId: own[1]!.id });
    n.disks = [{ key: '/', mount: '/', used_bytes: 12e9, total_bytes: 80e9, warn_pct: 80, full_in_days: null }];
  }
}

export function createFixtureAgentsClient(
  nodes: Record<string, Node[]>,
  sources: Record<string, Source[]>,
  /** Open issues. */
  issues: Record<string, Issue[]>,
  known: (projectId: string, path: string) => void,
  addStarterCard: FixtureBoard['addStarterCard'],
): AgentsClient {
  const list = (projectId: string) => (nodes[projectId] ??= []);
  const find = (projectId: string, agentId: string, path: string): Node => {
    known(projectId, path);
    const n = list(projectId).find((x) => x.id === agentId);
    if (!n) throw new ApiError(404, path, 'not found', 'not_found');
    return n;
  };
  const issue = (n: Node) => {
    const token = `za_ag_${randomToken(43)}`;
    n.token_hint = token.slice(-4);
    return token;
  };

  return {
    async listAgents(projectId) {
      known(projectId, `fixture:agents/${projectId}`);
      return list(projectId).map(toAgent);
    },
    async createAgent(projectId, input) {
      const path = `fixture:agents/${projectId}`;
      known(projectId, path);
      if (nameFault(input.name)) throw new ApiError(400, path, 'invalid name', 'invalid_request', 'name');
      if (list(projectId).length >= FIXTURE_MAX_DEVICES) {
        throw new ApiError(403, path, `Your plan allows ${FIXTURE_MAX_DEVICES} agents per project.`, 'plan_limit_exceeded');
      }
      const n: Node = {
        id: `ag_${randomToken(16)}`, project_id: projectId, name: input.name.trim(), role: input.kind, kind: '', agent_version: '', update: null,
        status: 'never_seen', interval_sec: null, last_seen_at: null, next_due_at: null, default_range: '1h', summary: null, token_hint: null,
        open_issues: 0, worst_severity: null, sources: [], collectors: [], latest: [], disks: [], folders: [], heartbeats: [],
      };
      const token = issue(n);
      list(projectId).push(n);
      if (input.add_starter_card) addStarterCard(projectId, { kind: 'device', node: n });
      return { agent: toAgent(n), token };
    },
    async rotateAgentToken(projectId, agentId) {
      return issue(find(projectId, agentId, `fixture:agents/${projectId}/${agentId}/rotate-token`));
    },
    async deleteAgent(projectId, agentId) {
      const n = find(projectId, agentId, `fixture:agents/${projectId}/${agentId}`);
      const own = new Set((sources[projectId] ?? []).filter((s) => s.agent_id === agentId).map((s) => s.id));
      issues[projectId] = (issues[projectId] ?? []).filter((i) => !own.has(i.source_id));
      nodes[projectId] = list(projectId).filter((x) => x !== n);
      sources[projectId] = (sources[projectId] ?? []).filter((s) => s.agent_id !== agentId);
    },
  };
}
