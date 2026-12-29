import type { ApiMode } from '../config/env';
import type { AnalyticsClient } from './analytics';
import type { BoardClient } from './board';
import type { AuthClient } from './auth';
import type { PasskeyClient } from './passkeys';
import type { ProjectsClient } from './projects';
import type { AgentsClient } from './agents';
import type { SinksClient } from './sinks';
import type { TeamClient } from './team';
import type { Session } from '../state/session';
import type {
  Account,
  ConnectionMode,
  ConnectionStatus,
  Issue,
  IssueStatus,
  Node,
  NodeMetrics,
  Project,
  SeriesWindow,
  Sink,
  Source,
} from './types';

/** The single seam between the UI and the ZeroAggro read API. Returns view models. */
export interface ZeroAggroClient {
  listProjects(): Promise<Project[]>;
  /** Without `status`, returns open and resolved issues. */
  listIssues(projectId: string, status?: IssueStatus): Promise<Issue[]>;
  listNodes(projectId: string): Promise<Node[]>;
  getNodeMetrics(projectId: string, nodeId: string, window: SeriesWindow): Promise<NodeMetrics>;
  listSources(projectId: string): Promise<Source[]>;
  /** Only when `capabilities.sinks`: the cloud's sinks. */
  listSinks(projectId: string): Promise<Sink[]>;
  /** Only when `capabilities.relaySinks`: the sinks in the relay's config file, each with `relay` set. */
  listRelaySinks(projectId: string): Promise<Sink[]>;
  /** Only when `capabilities.connectionEndpoint`: http mode derives the connection locally. */
  getConnectionStatus(): Promise<ConnectionStatus>;
  /** Only when `capabilities.account`: the signed-in cloud user (GET /api/v1/me). */
  getAccount(): Promise<Account>;
}

/**
 * Demo-only controls, offered by the fixture adapter so the mockup's toggles keep working.
 * Never present in http mode.
 */
export interface DemoControls {
  /** Resolve every open issue (true) or restore the demo set (false). */
  setAllClear(on: boolean): void;
  isAllClear(): boolean;
  setConnectionMode(mode: ConnectionMode): void;
  /** The first heartbeat of a device added in the demo, where nothing can really report. */
  simulateHeartbeat(projectId: string, nodeId: string): void;
}

export type { ApiMode };

/** What the backend behind the client can answer. Queries for a missing capability never run. */
export interface ApiCapabilities {
  /**
   * The server manages sinks over its API (cloud only): listSinks() and ApiContext.sinks. Reactive
   * in http mode: it follows the session's server kind.
   */
  readonly sinks: boolean;
  /**
   * The server is a relay: listRelaySinks() lists the sinks of its config file with their delivery
   * status, read-only. Reactive in http mode; never together with `sinks`.
   */
  readonly relaySinks: boolean;
  /** The sink types this server can create (GET /api/v1/server `sink_types`); empty without the API. */
  readonly sinkTypes: readonly string[];
  /** getConnectionStatus() is backed by data; otherwise the connection is derived locally. */
  connectionEndpoint: boolean;
  /**
   * The server has personal accounts (cloud only): the Account page, its sidebar entry and
   * getAccount(). Reactive in http mode: it follows the session's server kind.
   */
  readonly account: boolean;
  /**
   * The server has the analytics dashboard API (GET /api/v1/server `analytics`, cloud only): the
   * Analytics view, its nav entry and ApiContext.analytics. Reactive in http mode. Without it the
   * route redirects and no /analytics/ request is ever made.
   */
  readonly analytics: boolean;
  /**
   * The server offers passkeys for accounts (GET /api/v1/server `passkeys`, cloud only, ADR
   * 0016): the passkey buttons, the Passkeys card and ApiContext.passkeys. Reactive in http mode.
   */
  readonly passkeys: boolean;
  /** Passkey-only accounts are open (`passwordless_signup`): passkey sign-up, removing the password. */
  readonly passwordlessSignup: boolean;
}

export interface ApiContext {
  mode: ApiMode;
  client: ZeroAggroClient;
  capabilities: ApiCapabilities;
  /** Validated http(s) URL of ZeroAggro Cloud (VITE_CLOUD_URL); "Back to Cloud" navigates here only. */
  cloudUrl: string;
  /** http mode: the cookie session (login view, 401 handling, server kind). Fixture mode: none. */
  session: Session | null;
  /** Wall clock for relative times. The fixture pins it to the mockup's "now". */
  now: () => number;
  demo: DemoControls | null;
  /**
   * Account and session endpoints (login, password reset and change). http mode: the same client
   * the session uses. Fixture mode: an in-memory stand-in for the demo.
   */
  auth: AuthClient;
  /** Project details, create, rename and delete (#249). Only when `capabilities.account`. */
  projects: ProjectsClient;
  /** Members and invitations of cloud projects. Only when `capabilities.account`. */
  team: TeamClient;
  /** Device changes (create, rotate the token, delete). Only on the cloud (`capabilities.account`) and in the demo. */
  agents: AgentsClient;
  /** Sink changes (create, edit, delete, test, rotate). Only when `capabilities.sinks`. */
  sinks: SinksClient;
  /** Analytics apps and queries. Only when `capabilities.analytics`. */
  analytics: AnalyticsClient;
  /** The project board. Only on the cloud (`capabilities.account`) and in the demo's cloud mode. */
  board: BoardClient;
  /** Passkey ceremonies and the account's passkeys. Only when `capabilities.passkeys`. */
  passkeys: PasskeyClient;
}
