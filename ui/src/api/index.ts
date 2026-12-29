import type { ApiContext, ApiMode } from './client';
import { createAgentsClient } from './agents';
import { createAnalyticsClient } from './analytics';
import { createAuthClient } from './auth';
import { createBoardClient } from './board';
import { createHttpClient, type FetchLike } from './http';
import { createPasskeyClient } from './passkeys';
import { createProjectsClient } from './projects';
import { createBrowserWebAuthn, type WebAuthnBrowser } from './webauthn';
import { createSinksClient } from './sinks';
import { createTeamClient } from './team';
import { createSession } from '../state/session';
import { resolveApiMode, resolveCloudUrl } from '../config/env';

export type { ApiCapabilities, ApiContext, ApiMode, DemoControls, ZeroAggroClient } from './client';
export type { AuthClient, Credentials, LoginMethod, ServerInfo, ServerKind } from './auth';
export type { AgentsClient } from './agents';
export type { SinksClient } from './sinks';
export type { AnalyticsAppPatch, AnalyticsClient, AnalyticsPropQuery, AnalyticsStatInput, AnalyticsStatPatch } from './analytics';
export type { BoardCardInput, BoardCardPatch, BoardClient, BoardPreviewInput } from './board';
export type { ProjectsClient } from './projects';
export type { TeamClient } from './team';
export type { PasskeyClient, PasskeyProof } from './passkeys';
export { ApiError, describeApiError } from './errors';
export { resolveApiMode, resolveCloudUrl } from '../config/env';

export interface ApiFactoryOptions {
  mode: ApiMode;
  baseUrl?: string;
  /** Validated Cloud URL; defaults to https://app.zeroaggro.com. */
  cloudUrl?: string;
  fetch?: FetchLike;
  /** The browser's passkey prompt; tests inject a fake. Default: the real navigator.credentials. */
  webauthn?: WebAuthnBrowser;
  /** Lazy loader for the fixture adapter; absent in http builds so fixtures are not bundled. */
  loadFixture?: () => Promise<typeof import('./fixture')>;
}

export async function buildApi(options: ApiFactoryOptions): Promise<ApiContext> {
  const cloudUrl = resolveCloudUrl(options.cloudUrl);
  if (options.mode === 'http') {
    const auth = createAuthClient({ baseUrl: options.baseUrl, fetch: options.fetch });
    const session = createSession(auth);
    return {
      mode: 'http',
      client: createHttpClient({ baseUrl: options.baseUrl, fetch: options.fetch, auth: session }),
      capabilities: {
        // The cloud's sinks are managed here; the relay's live in its config file and are only listed.
        get sinks() {
          return session.state.server?.kind === 'cloud';
        },
        get relaySinks() {
          return session.state.server?.kind === 'relay';
        },
        get sinkTypes() {
          return session.state.server?.kind === 'cloud' ? session.state.server.sinkTypes : [];
        },
        connectionEndpoint: false,
        // Accounts exist only on the cloud; the relay has one admin token and no users.
        get account() {
          return session.state.server?.kind === 'cloud';
        },
        // Only a server that says so (the cloud); the relay leaves the field out.
        get analytics() {
          return session.state.server?.analytics === true;
        },
        // ServerInfo already folds these to false for anything but a cloud that offers them.
        get passkeys() {
          return session.state.server?.passkeys === true;
        },
        get passwordlessSignup() {
          return session.state.server?.passwordlessSignup === true;
        },
      },
      cloudUrl,
      session,
      now: () => Date.now(),
      demo: null,
      auth,
      projects: createProjectsClient({ baseUrl: options.baseUrl, fetch: options.fetch, auth: session }),
      team: createTeamClient({ baseUrl: options.baseUrl, fetch: options.fetch, auth: session }),
      agents: createAgentsClient({ baseUrl: options.baseUrl, fetch: options.fetch, auth: session }),
      sinks: createSinksClient({ baseUrl: options.baseUrl, fetch: options.fetch, auth: session }),
      analytics: createAnalyticsClient({ baseUrl: options.baseUrl, fetch: options.fetch, auth: session }),
      board: createBoardClient({ baseUrl: options.baseUrl, fetch: options.fetch, auth: session }),
      passkeys: createPasskeyClient({ baseUrl: options.baseUrl, fetch: options.fetch, webauthn: options.webauthn ?? createBrowserWebAuthn() }),
    };
  }
  if (!options.loadFixture) throw new Error('Fixture mode requested but the fixture adapter is not bundled');
  const { createFixtureApi } = await options.loadFixture();
  return { ...createFixtureApi(), cloudUrl };
}

/** Production entry: reads the build-time env. */
export function createApi(): Promise<ApiContext> {
  return buildApi({
    mode: resolveApiMode(import.meta.env.VITE_API_MODE),
    baseUrl: import.meta.env.VITE_API_BASE_URL,
    cloudUrl: import.meta.env.VITE_CLOUD_URL,
    // Statically folded by Vite: unless VITE_API_MODE is exactly "fixture" the dynamic import
    // disappears from the bundle. resolveApiMode() rejects every other spelling.
    loadFixture: import.meta.env.VITE_API_MODE === 'fixture' ? () => import('./fixture') : undefined,
  });
}
