/**
 * Changes to a cloud project's sinks (ADR 0011): create, update, delete, test and rotate the
 * webhook secret. Cloud only (ApiCapabilities.sinks); the relay's sinks live in its config file.
 * Reads stay on ZeroAggroClient.listSinks. Every request belongs to the signed-in session, so a
 * 401 ends it like a read does. Viewers get 403 on every call here.
 */
import { endpoints } from './endpoints';
import { checkedBody, createSessionCaller, type HttpClientOptions } from './http';
import { mapSink, mapSinkTestResult, mapSinkWithSecret } from './map';
import type { NewSinkInput, Sink, SinkPatch, SinkTestResult, SinkWithSecret } from './types';
import { isWireSink, isWireSinkTestResult } from './wire';

export interface SinksClient {
  getSink(projectId: string, sinkId: string): Promise<Sink>;
  /** 201; a webhook sink's signing secret comes back this once. 409 for a second sink on one Telegram chat. */
  createSink(projectId: string, input: NewSinkInput): Promise<SinkWithSecret>;
  /** Omitted fields stay; an omitted secret is kept. */
  updateSink(projectId: string, sinkId: string, patch: SinkPatch): Promise<Sink>;
  deleteSink(projectId: string, sinkId: string): Promise<void>;
  /**
   * One test message through the saved sink: 200 with the outcome whatever the target did. Over
   * the sink's (10/h) or the project's (30/h) budget: ApiError 429 with retryAfterSec.
   */
  testSink(projectId: string, sinkId: string): Promise<SinkTestResult>;
  /** Webhook sinks: replaces the signing secret at once and returns it this once. */
  rotateSecret(projectId: string, sinkId: string): Promise<SinkWithSecret>;
}

export function createSinksClient(options: HttpClientOptions = {}): SinksClient {
  const call = createSessionCaller(options);
  return {
    async getSink(projectId, sinkId) {
      const path = endpoints.sink(projectId, sinkId);
      return mapSink(checkedBody(await call(path), path, isWireSink), projectId);
    },
    async createSink(projectId, input) {
      const path = endpoints.sinks(projectId);
      return mapSinkWithSecret(checkedBody(await call(path, { method: 'POST', json: input }), path, isWireSink), projectId);
    },
    async updateSink(projectId, sinkId, patch) {
      const path = endpoints.sink(projectId, sinkId);
      return mapSink(checkedBody(await call(path, { method: 'PATCH', json: patch }), path, isWireSink), projectId);
    },
    async deleteSink(projectId, sinkId) {
      await call(endpoints.sink(projectId, sinkId), { method: 'DELETE' });
    },
    async testSink(projectId, sinkId) {
      const path = endpoints.sinkTest(projectId, sinkId);
      return mapSinkTestResult(checkedBody(await call(path, { method: 'POST' }), path, isWireSinkTestResult));
    },
    async rotateSecret(projectId, sinkId) {
      const path = endpoints.sinkRotateSecret(projectId, sinkId);
      return mapSinkWithSecret(checkedBody(await call(path, { method: 'POST' }), path, isWireSink), projectId);
    },
  };
}
