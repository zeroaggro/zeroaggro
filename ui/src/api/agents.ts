/**
 * The devices of a cloud project as the API manages them (store.Agent): create, rotate the ingest
 * token and delete. Cloud only: a relay's devices are declared in its relay.json. What a device
 * reports is read through ZeroAggroClient.listNodes, under the same ID.
 *
 * The ingest token is in the answer of a create or a rotation and nowhere else; the server keeps
 * only a hash. Callers hold it in component memory while it is shown and never store it.
 */
import { endpoints } from './endpoints';
import { checkedBody, createSessionCaller, type HttpClientOptions } from './http';
import { mapAgent } from './map';
import type { Agent, AgentWithToken, NewAgentInput } from './types';
import { isWireAgentCreated, isWireAgentList, isWireAgentToken } from './wire';

export interface AgentsClient {
  /** Viewer+. */
  listAgents(projectId: string): Promise<Agent[]>;
  /** Editor+: 201. Over the plan's device limit: ApiError 403 plan_limit_exceeded. */
  createAgent(projectId: string, input: NewAgentInput): Promise<AgentWithToken>;
  /** Editor+: a new ingest token, returned this once; the old one stops working at once. */
  rotateAgentToken(projectId: string, agentId: string): Promise<string>;
  /** Editor+: revokes the token and removes the device's sources, metrics and open issues. */
  deleteAgent(projectId: string, agentId: string): Promise<void>;
}

export function createAgentsClient(options: HttpClientOptions = {}): AgentsClient {
  const call = createSessionCaller(options);
  return {
    async listAgents(projectId) {
      const path = endpoints.agents(projectId);
      return checkedBody(await call(path), path, isWireAgentList).map(mapAgent);
    },
    async createAgent(projectId, input) {
      const path = endpoints.agents(projectId);
      const json: NewAgentInput = { name: input.name, kind: input.kind };
      if (input.add_starter_card) json.add_starter_card = true;
      const body = checkedBody(await call(path, { method: 'POST', json }), path, isWireAgentCreated);
      return { agent: mapAgent(body.agent), token: body.token };
    },
    async rotateAgentToken(projectId, agentId) {
      const path = endpoints.agentRotateToken(projectId, agentId);
      return checkedBody(await call(path, { method: 'POST' }), path, isWireAgentToken).token;
    },
    async deleteAgent(projectId, agentId) {
      await call(endpoints.agent(projectId, agentId), { method: 'DELETE' });
    },
  };
}
