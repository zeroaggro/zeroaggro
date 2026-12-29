import { encodeSeriesWindow } from '../domain/analyticsQuery';
import type { IssueStatus, SeriesWindow } from './types';

/**
 * The ONLY place REST paths are defined: exactly the read API frozen in docs/adr/0003-read-api.md
 * and its browser-session endpoints.
 * Every project ID, node ID and source ID is ONE path segment, so `/` inside an ID is escaped
 * (`host/cpu` → `host%2Fcpu`); servers unescape it once.
 */
const API = '/api/v1';
const seg = (s: string) => encodeURIComponent(s);
const project = (projectId: string) => `${API}/projects/${seg(projectId)}`;
const agent = (projectId: string, agentId: string) => `${project(projectId)}/agents/${seg(agentId)}`;
const analyticsApp = (projectId: string, appId: string) => `${project(projectId)}/analytics/apps/${seg(appId)}`;
/** An analytics query string (domain/analyticsQuery.ts encodeAnalyticsQuery), already encoded. */
const withQuery = (path: string, encoded: string) => (encoded ? `${path}?${encoded}` : path);

function query(params: Record<string, string | number | undefined>): string {
  const parts = Object.entries(params)
    .filter((e): e is [string, string | number] => e[1] !== undefined)
    .map(([k, v]) => `${seg(k)}=${seg(String(v))}`);
  return parts.length ? `?${parts.join('&')}` : '';
}

const boardCard = (projectId: string, cardId: string) => `${project(projectId)}/board/cards/${seg(cardId)}`;

export const endpoints = {
  /** Unauthenticated: which receiver this is and which login form it takes. */
  server: () => `${API}/server`,
  /** 401 when logged out. Cloud: DELETE deletes the account (verified session, ADR 0007). */
  me: () => `${API}/me`,
  /** Cloud only, any session: the account's data as a JSON download (ADR 0007). */
  meExport: () => `${API}/me/export`,
  /** Cloud only, verified session: what deleting the account would do now. */
  meDeletion: () => `${API}/me/deletion`,
  login: () => `${API}/auth/login`,
  logout: () => `${API}/auth/logout`,
  /** Cloud, no session (ADR 0005): 202 whether or not the email has an account. */
  register: () => `${API}/auth/register`,
  /** Cloud, no session: 202 whether or not the email needs a new token. */
  resendVerification: () => `${API}/auth/resend-verification`,
  /** Cloud, no session: confirms the email and signs in like a login. */
  verifyEmail: () => `${API}/auth/verify-email`,
  /** GET lists the caller's projects; cloud (#249): POST creates one, owned by the caller. */
  projects: () => `${API}/projects`,
  /** Cloud (#249): GET details and limits (any member); PATCH renames, DELETE deletes (owner). */
  project,
  /** Cloud, owner only: what deleting the project would do now. */
  projectDeletion: (projectId: string) => `${project(projectId)}/deletion`,
  /** Without `status`, open and resolved; `limit` (0..500) caps resolved rows only. */
  issues: (projectId: string, status?: IssueStatus, limit?: number) => `${project(projectId)}/issues${query({ status, limit })}`,
  nodes: (projectId: string) => `${project(projectId)}/nodes`,
  /** Cloud: GET lists the devices (viewer+), POST creates one (editor+) and answers its token once. */
  agents: (projectId: string) => `${project(projectId)}/agents`,
  /** Cloud, editor+: DELETE removes the device and everything it reported. */
  agent,
  /** Cloud, editor+: POST replaces the ingest token and returns the new one once. */
  agentRotateToken: (projectId: string, agentId: string) => `${agent(projectId, agentId)}/rotate-token`,
  nodeMetrics: (projectId: string, nodeId: string, window: SeriesWindow) =>
    withQuery(`${project(projectId)}/nodes/${seg(nodeId)}/metrics`, encodeSeriesWindow(window)),
  sources: (projectId: string) => `${project(projectId)}/sources`,
  /** One source, for the coming cloud mutations (ADR: the source ID is one escaped segment). */
  source: (projectId: string, sourceId: string) => `${project(projectId)}/sources/${seg(sourceId)}`,
  /** Cloud (ADR 0011): GET lists (any role), POST creates (editor+). */
  sinks: (projectId: string) => `${project(projectId)}/sinks`,
  /** One sink; its ID ("webhook:…", "telegram:-100…") is one escaped segment. GET, PATCH, DELETE. */
  sink: (projectId: string, sinkId: string) => `${project(projectId)}/sinks/${seg(sinkId)}`,
  /** Editor+: one test message through the saved sink. */
  sinkTest: (projectId: string, sinkId: string) => `${project(projectId)}/sinks/${seg(sinkId)}/test`,
  /** Editor+, webhook sinks: a new signing secret, shown once in the answer. */
  sinkRotateSecret: (projectId: string, sinkId: string) => `${project(projectId)}/sinks/${seg(sinkId)}/rotate-secret`,
  /** Cloud: the project's members (any role reads; owners change roles and remove). */
  members: (projectId: string) => `${project(projectId)}/members`,
  member: (projectId: string, userId: string) => `${project(projectId)}/members/${seg(userId)}`,
  /** Cloud, owner only: the project's pending invitations; POST invites. */
  projectInvitations: (projectId: string) => `${project(projectId)}/invitations`,
  projectInvitation: (projectId: string, invitationId: string) => `${project(projectId)}/invitations/${seg(invitationId)}`,
  /** Cloud: the invitations pending for the caller's own verified address. */
  myInvitations: () => `${API}/invitations`,
  acceptInvitation: (invitationId: string) => `${API}/invitations/${seg(invitationId)}/accept`,
  declineInvitation: (invitationId: string) => `${API}/invitations/${seg(invitationId)}/decline`,
  /** Cloud only, no session: mails a reset link if the email has an account (always 202). */
  forgotPassword: () => `${API}/auth/forgot-password`,
  /** Cloud only, no session: redeems the mailed reset token (204, no cookie). */
  resetPassword: () => `${API}/auth/reset-password`,
  /** Cloud only, verified session: new password; other sessions end, this one gets a new cookie. */
  changePassword: () => `${API}/auth/change-password`,
  /* Passkeys (cloud, ADR 0016). Every ceremony is a begin and a finish. */
  /** No session: a discoverable sign-in (no email). */
  passkeyLoginBegin: () => `${API}/auth/passkey/login/begin`,
  passkeyLoginFinish: () => `${API}/auth/passkey/login/finish`,
  /** No session: the first passkey of a passkey sign-up, with the mailed za_v_ token; signs in. */
  verifyPasskeyBegin: () => `${API}/auth/verify-email/passkey/begin`,
  verifyPasskeyFinish: () => `${API}/auth/verify-email/passkey/finish`,
  /** No session: a new passkey with the mailed za_r_ reset token; ends every session, signs in. */
  recoverPasskeyBegin: () => `${API}/auth/recover/passkey/begin`,
  recoverPasskeyFinish: () => `${API}/auth/recover/passkey/finish`,
  /*
   * Invite-token sign-up (#244), no session: inspect a mailed za_i_ token, then sign the invited
   * address up with a passkey (begin, finish) or a password; both finishes sign in.
   */
  inviteInspect: () => `${API}/auth/invite/inspect`,
  invitePasskeyBegin: () => `${API}/auth/invite/passkey/begin`,
  invitePasskeyFinish: () => `${API}/auth/invite/passkey/finish`,
  invitePassword: () => `${API}/auth/invite/password`,
  /** Verified session: GET lists the account's passkeys. */
  accountPasskeys: () => `${API}/account/passkeys`,
  /** Verified session: PATCH renames, DELETE revokes one passkey. */
  accountPasskey: (passkeyId: string) => `${API}/account/passkeys/${seg(passkeyId)}`,
  /** Verified session: begin needs the current password or a passkey proof. */
  addPasskeyBegin: () => `${API}/account/passkeys/add/begin`,
  addPasskeyFinish: () => `${API}/account/passkeys/add/finish`,
  /** Verified session: a passkey re-authentication, the proof of a sensitive change. */
  reauthPasskeyBegin: () => `${API}/account/reauth/passkey/begin`,
  /** Verified passwordless session: sets a password (with a passkey proof). */
  setPassword: () => `${API}/auth/password/set`,
  /** Verified session, DELETE: removes the password (with a passkey proof); rollout-gated (403). */
  password: () => `${API}/auth/password`,
  /** Cloud only (ADR 0015): GET lists the project's analytics apps (viewer+), POST creates one (editor+). */
  analyticsApps: (projectId: string) => `${project(projectId)}/analytics/apps`,
  /** One analytics app: GET (viewer+), PATCH and DELETE (editor+). */
  analyticsApp,
  /** Editor+: a new public key, returned once; the old one stops working at once. */
  analyticsRotateKey: (projectId: string, appId: string) => `${analyticsApp(projectId, appId)}/rotate-key`,
  /** Viewer+ queries; `query` is encodeAnalyticsQuery's output. */
  analyticsOverview: (projectId: string, appId: string, query: string) => withQuery(`${analyticsApp(projectId, appId)}/overview`, query),
  analyticsTrend: (projectId: string, appId: string, query: string) => withQuery(`${analyticsApp(projectId, appId)}/trend`, query),
  /** One metric of the app over time (domain/analyticsQuery.ts encodeAppSeriesQuery). */
  analyticsSeries: (projectId: string, appId: string, query: string) => withQuery(`${analyticsApp(projectId, appId)}/series`, query),
  analyticsLevels: (projectId: string, appId: string, query: string) => withQuery(`${analyticsApp(projectId, appId)}/levels`, query),
  analyticsEvents: (projectId: string, appId: string, query: string) => withQuery(`${analyticsApp(projectId, appId)}/events`, query),
  /** The prop key is one escaped segment; the query must name the event. */
  analyticsProp: (projectId: string, appId: string, propKey: string, query: string) =>
    withQuery(`${analyticsApp(projectId, appId)}/props/${seg(propKey)}`, query),
  /** The custom board (#258), viewer+: every stat with its values. */
  analyticsBoard: (projectId: string, appId: string, query: string) => withQuery(`${analyticsApp(projectId, appId)}/board`, query),
  /** The live card alone; `query` is encodeFacets' output (no range). */
  analyticsBoardLive: (projectId: string, appId: string, query: string) => withQuery(`${analyticsApp(projectId, appId)}/board/live`, query),
  /** Editor+: POST adds a stat. */
  analyticsStats: (projectId: string, appId: string) => `${analyticsApp(projectId, appId)}/stats`,
  /** Editor+: PATCH changes how a stat is shown, DELETE removes it. */
  analyticsStat: (projectId: string, appId: string, statId: string) => `${analyticsApp(projectId, appId)}/stats/${seg(statId)}`,
  /** Editor+: PUT the board's order. */
  analyticsStatsOrder: (projectId: string, appId: string) => `${analyticsApp(projectId, appId)}/stats/order`,
  /** The project board (cloud only, ADR 0018), viewer+: its cards and the fleet health. */
  board: (projectId: string) => `${project(projectId)}/board`,
  /** Editor+: POST adds a card. */
  boardCards: (projectId: string) => `${project(projectId)}/board/cards`,
  /** Editor+: PATCH and DELETE. */
  boardCard,
  /** Viewer+: the card's values; `query` is encodeSeriesWindow's output, "" for the card's own window. */
  boardCardData: (projectId: string, cardId: string, query: string) => withQuery(`${boardCard(projectId, cardId)}/data`, query),
  /** Editor+: PUT the board's order. */
  boardOrder: (projectId: string) => `${project(projectId)}/board/order`,
  /** Viewer+: POST evaluates a card that isn't saved. */
  boardPreview: (projectId: string) => `${project(projectId)}/board/preview`,
} as const;
