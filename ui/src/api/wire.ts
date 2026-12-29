/**
 * Exact TypeScript mirrors of the frozen read API (docs/adr/0003-read-api.md):
 * the DTOs in public/pkg/api and protocol.Issue in public/pkg/protocol, plus runtime guards.
 *
 * Guards check the envelope and EVERY item. One malformed item rejects the whole response
 * (dropping it could hide a critical issue and show a false "All clear"). Unknown fields are
 * ignored (ADR "Additive fields"); unknown severity/role strings pass and fall back in the UI.
 * Only http.ts and map.ts use these types; views use the view models in ./types.
 */
import { toMs } from '../domain/format';
import type { CreationOptionsJSON, CredentialJSON, RequestOptionsJSON } from './webauthn';

/** RFC3339 UTC timestamp exactly as the server sent it. Never re-format it (ADR Encoding). */
export type WireTime = string;

/** All codes of api.ErrorCode (public/pkg/api/errors.go). */
export const API_ERROR_CODES = [
  'invalid_batch',
  'unsupported_version',
  'upgrade_required',
  'invalid_query',
  'invalid_request',
  'unauthorized',
  'forbidden',
  'forbidden_source',
  'source_cap_exceeded',
  'reserved_source',
  'email_unverified',
  'plan_limit_exceeded',
  'not_found',
  'method_not_allowed',
  'conflict',
  'batch_too_large',
  'unsupported_media_type',
  'rate_limited',
  'internal_error',
  'unavailable',
] as const;

export type ApiErrorCode = (typeof API_ERROR_CODES)[number];

/** Maps any value to a known code; unknown codes are `internal_error` (ADR Errors table). */
export function toApiErrorCode(v: unknown): ApiErrorCode {
  return typeof v === 'string' && (API_ERROR_CODES as readonly string[]).includes(v) ? (v as ApiErrorCode) : 'internal_error';
}

/** api.ErrorResponse: the body of every 4xx/5xx. `field` is omitted when empty. */
export interface WireErrorResponse {
  error: { code: string; message: string; field?: string };
}

/* ───────── Resources ───────── */

/** protocol.Severity / api.Role: known values, but any string passes the guard. */
export type WireSeverity = 'info' | 'warn' | 'critical' | (string & {});
export type WireRole = 'owner' | 'editor' | 'viewer' | (string & {});
export type WireIssueStatus = 'open' | 'resolved';
/** Frozen by the ADR's node status table; another value is a contract break and rejected. */
export type WireNodeStatus = 'ok' | 'late' | 'missing' | 'never_seen';
const NODE_STATUSES: readonly string[] = ['ok', 'late', 'missing', 'never_seen'] satisfies WireNodeStatus[];
export type WireRange = '1h' | '6h' | '24h' | '7d' | '30d' | '90d' | '365d';
const RANGES: readonly string[] = ['1h', '6h', '24h', '7d', '30d', '90d', '365d'] satisfies WireRange[];

export type WireResolution = 'raw' | '5m' | '1h' | '1d';
const RESOLUTIONS: readonly string[] = ['raw', '5m', '1h', '1d'] satisfies WireResolution[];

/** api.Project */
export interface WireProject {
  id: string;
  name: string;
  role: WireRole;
  /**
   * Additive (cloud, #198): the metric ranges the project's plan allows. Absent from the relay and
   * an older cloud; a range this SPA does not know passes and is left out by the mapping.
   */
  allowed_metric_ranges?: string[];
}

/** protocol.Issue */
export interface WireIssue {
  id: string;
  project_id: string;
  source_id: string;
  stable_key: string;
  severity: WireSeverity;
  title: string;
  detail: string;
  url: string;
  route_tags: string[];
  status: WireIssueStatus;
  first_seen_at: WireTime;
  last_seen_at: WireTime;
  resolved_at: WireTime | null;
}

/** api.LatestMetric */
export interface WireLatestMetric {
  source_id: string;
  metric_name: string;
  time: WireTime;
  value: number;
}

/** protocol.UpdateMode: closed in Go, but an unknown string passes the guard and falls back in the UI. */
export type WireUpdateMode = 'auto' | 'notify' | 'off' | (string & {});
/** protocol.UpdateChannel: closed in Go; an unknown string passes like WireUpdateMode. */
export type WireUpdateChannel = 'stable' | 'edge' | (string & {});
/** protocol.UpdateState: an OPEN value in Go; later agents may report states not listed here. */
export type WireUpdateState =
  | 'off' | 'idle' | 'up_to_date' | 'available' | 'deferred' | 'verifying' | 'rolled_back' | 'blocked' | 'error'
  | (string & {});

/**
 * protocol.UpdateStatus, the self-update status of a node's last accepted heartbeat (#115). Every
 * omitempty field is absent when unset. A host updater (ADR 0010) sets `component` and
 * `current_version` for the service it manages; its own version is the node's `agent_version`.
 */
export interface WireUpdateStatus {
  component?: string;
  current_version?: string;
  mode: WireUpdateMode;
  channel?: WireUpdateChannel;
  state: WireUpdateState;
  available_version?: string;
  security_forced?: boolean;
  last_check_at?: WireTime;
  last_error?: string;
  rolled_back_from?: string;
}

/** protocol.CollectorSummary: how many collectors of one kind a relay runs; the kind is an open code. */
export interface WireCollectorSummary {
  kind: string;
  total: number;
  ok: number;
  failing: number;
}

/** api.Node */
export interface WireNode {
  id: string;
  project_id: string;
  name: string;
  hostname: string;
  agent_version: string;
  os: string;
  arch: string;
  interval_sec: number | null;
  status: WireNodeStatus;
  first_seen_at: WireTime | null;
  last_seen_at: WireTime | null;
  next_due_at: WireTime | null;
  open_issues: number;
  worst_severity: WireSeverity | null;
  sources: string[];
  latest: WireLatestMetric[];
  /** Additive (#115): omitted when the node reported none, before its first heartbeat, or when unreadable. */
  update?: WireUpdateStatus | null;
  /** Additive (#150): "relay" for a home relay, omitted for an agent. */
  kind?: string;
  /** Additive (#150): the collector counts of a relay's last heartbeat; omitted when it sent none. */
  collectors?: WireCollectorSummary[];
}

/** store.Agent of the cloud: what the device endpoints answer. */
export interface WireAgent {
  id: string;
  name: string;
  kind: string;
  /** pending | online | offline */
  status: string;
  last_seen_at: WireTime | null;
}
export interface WireAgentCreated { agent: WireAgent; token: string }

/** api.MetricSeries: `values` has one entry per bucket; null = no samples in that bucket. */
export interface WireMetricSeries {
  source_id: string;
  metric_name: string;
  unit: string;
  values: (number | null)[];
}

/** api.MetricsResponse */
export interface WireMetricsResponse {
  node_id: string;
  /** "" for an explicit window. */
  range: WireRange | '';
  start_at: WireTime;
  step_sec: number;
  /** With bucket_sec (the same as step_sec) an additive field of #278. */
  resolution?: WireResolution;
  bucket_sec?: number;
  series: WireMetricSeries[];
}

/** api.Source, plus the cloud's optional additive fields (ADR "Additive fields"). */
export interface WireSource {
  id: string;
  agent_id: string;
  enabled: boolean;
  receiver_owned: boolean;
  created_at: WireTime;
  /** Cloud only. */
  type?: string;
  /** Cloud only. */
  interval_sec?: number | null;
  /** Cloud only; opaque to the SPA. */
  config?: unknown;
  /** Cloud only. */
  auto_claimed?: boolean;
}

export interface WireProjectsResponse { projects: WireProject[] }
export interface WireIssuesResponse { issues: WireIssue[] }
export interface WireNodesResponse { nodes: WireNode[] }
export interface WireSourcesResponse { sources: WireSource[] }

/* ───────── Guards ───────── */

type Obj = Record<string, unknown>;

const isObj = (v: unknown): v is Obj => typeof v === 'object' && v !== null && !Array.isArray(v);
const isStr = (v: unknown): v is string => typeof v === 'string';
const isNonEmpty = (v: unknown): v is string => typeof v === 'string' && v.length > 0;
const isNum = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v);
const isInt = (v: unknown): v is number => Number.isInteger(v);
const isBool = (v: unknown): v is boolean => typeof v === 'boolean';
const isTime = (v: unknown): v is WireTime => typeof v === 'string' && toMs(v) !== null;
const isNullable = <T>(g: (v: unknown) => v is T) => (v: unknown): v is T | null => v === null || g(v);
const isArrayOf = <T>(g: (v: unknown) => v is T) => (v: unknown): v is T[] => Array.isArray(v) && v.every(g);
const isStrArray = isArrayOf(isStr);
/** An omitempty field: absent, or of its documented type. */
const isOpt = <T>(g: (v: unknown) => v is T) => (v: unknown): v is T | undefined => v === undefined || g(v);

/** The guard building blocks, for the wire mirrors kept in their own files (analyticsWire.ts). */
export const guards = { isObj, isStr, isNonEmpty, isNum, isInt, isBool, isTime, isNullable, isArrayOf, isOpt } as const;

export function isWireProject(v: unknown): v is WireProject {
  return isObj(v) && isNonEmpty(v.id) && isStr(v.name) && isStr(v.role) && isOpt(isStrArray)(v.allowed_metric_ranges);
}

export function isWireIssue(v: unknown): v is WireIssue {
  if (!isObj(v)) return false;
  const base =
    isNonEmpty(v.id) && isStr(v.project_id) && isStr(v.source_id) && isStr(v.stable_key) && isStr(v.severity) &&
    isStr(v.title) && isStr(v.detail) && isStr(v.url) && isStrArray(v.route_tags) &&
    isTime(v.first_seen_at) && isTime(v.last_seen_at);
  if (!base) return false;
  // resolved_at is null exactly while open (protocol.Issue.Validate).
  if (v.status === 'open') return v.resolved_at === null;
  if (v.status === 'resolved') return isTime(v.resolved_at);
  return false;
}

function isWireLatestMetric(v: unknown): v is WireLatestMetric {
  return isObj(v) && isStr(v.source_id) && isStr(v.metric_name) && isTime(v.time) && isNum(v.value);
}

/** Mode and state are required (UpdateStatus.Validate); unknown values of either pass. */
export function isWireUpdateStatus(v: unknown): v is WireUpdateStatus {
  return (
    isObj(v) && isNonEmpty(v.mode) && isNonEmpty(v.state) && isOpt(isStr)(v.component) && isOpt(isStr)(v.current_version) &&
    isOpt(isStr)(v.channel) && isOpt(isStr)(v.available_version) && isOpt(isBool)(v.security_forced) &&
    isOpt(isTime)(v.last_check_at) && isOpt(isStr)(v.last_error) && isOpt(isStr)(v.rolled_back_from)
  );
}

function isWireCollectorSummary(v: unknown): v is WireCollectorSummary {
  return isObj(v) && isNonEmpty(v.kind) && isInt(v.total) && isInt(v.ok) && isInt(v.failing);
}

function isWireAgent(v: unknown): v is WireAgent {
  return isObj(v) && isNonEmpty(v.id) && isStr(v.name) && isNonEmpty(v.kind) && isNonEmpty(v.status) && isNullable(isTime)(v.last_seen_at);
}
/** GET …/agents answers a bare array (unlike the read API's envelopes). */
export const isWireAgentList: (v: unknown) => v is WireAgent[] = isArrayOf(isWireAgent);
export function isWireAgentCreated(v: unknown): v is WireAgentCreated {
  return isObj(v) && isWireAgent(v.agent) && isNonEmpty(v.token);
}
export function isWireAgentToken(v: unknown): v is { token: string } {
  return isObj(v) && isNonEmpty(v.token);
}

export function isWireNode(v: unknown): v is WireNode {
  return (
    isObj(v) && isNonEmpty(v.id) && isStr(v.project_id) && isStr(v.name) && isStr(v.hostname) &&
    isStr(v.agent_version) && isStr(v.os) && isStr(v.arch) && isNullable(isInt)(v.interval_sec) &&
    isStr(v.status) && NODE_STATUSES.includes(v.status) &&
    isNullable(isTime)(v.first_seen_at) && isNullable(isTime)(v.last_seen_at) && isNullable(isTime)(v.next_due_at) &&
    isInt(v.open_issues) && isNullable(isStr)(v.worst_severity) && isStrArray(v.sources) &&
    isArrayOf(isWireLatestMetric)(v.latest) && isOpt(isNullable(isWireUpdateStatus))(v.update) &&
    isOpt(isStr)(v.kind) && isOpt(isArrayOf(isWireCollectorSummary))(v.collectors)
  );
}

const isWireRange = (v: unknown): v is WireRange => isStr(v) && RANGES.includes(v);
export const isWireResolution = (v: unknown): v is WireResolution => isStr(v) && RESOLUTIONS.includes(v);

function isWireMetricSeries(v: unknown): v is WireMetricSeries {
  return isObj(v) && isStr(v.source_id) && isStr(v.metric_name) && isStr(v.unit) && isArrayOf(isNullable(isNum))(v.values);
}

export function isWireMetricsResponse(v: unknown): v is WireMetricsResponse {
  if (!isObj(v)) return false;
  if (!(isStr(v.node_id) && (v.range === '' || isWireRange(v.range)) && isTime(v.start_at) && isInt(v.step_sec) && v.step_sec > 0)) return false;
  if (!isOpt(isWireResolution)(v.resolution) || !(v.bucket_sec === undefined || v.bucket_sec === v.step_sec)) return false;
  if (!isArrayOf(isWireMetricSeries)(v.series)) return false;
  // Every series shares one bucket axis (ADR: the same number of values each).
  const n = v.series[0]?.values.length;
  return v.series.every((s) => s.values.length === n);
}

export function isWireSource(v: unknown): v is WireSource {
  if (!isObj(v)) return false;
  if (!(isNonEmpty(v.id) && isStr(v.agent_id) && isBool(v.enabled) && isBool(v.receiver_owned) && isTime(v.created_at))) return false;
  // Additive cloud fields: ignored when absent, but a present one must have its documented type.
  if ('type' in v && v.type !== undefined && !isStr(v.type)) return false;
  if ('interval_sec' in v && v.interval_sec !== undefined && !isNullable(isInt)(v.interval_sec)) return false;
  if ('auto_claimed' in v && v.auto_claimed !== undefined && !isBool(v.auto_claimed)) return false;
  return true;
}

/** `{"<key>": [item, …]}`; a bare array or a null list is rejected (ADR: lists are always arrays). */
function envelope<K extends string, T>(key: K, item: (v: unknown) => v is T) {
  return (body: unknown): body is Record<K, T[]> => isObj(body) && isArrayOf(item)(body[key]);
}

export const isWireProjectsResponse: (b: unknown) => b is WireProjectsResponse = envelope('projects', isWireProject);
export const isWireIssuesResponse: (b: unknown) => b is WireIssuesResponse = envelope('issues', isWireIssue);
export const isWireNodesResponse: (b: unknown) => b is WireNodesResponse = envelope('nodes', isWireNode);
export const isWireSourcesResponse: (b: unknown) => b is WireSourcesResponse = envelope('sources', isWireSource);

/* ───────── Account (cloud GET /api/v1/me, ADR 0003 "Browser sessions") ───────── */

/** store.User of the cloud. */
export interface WireUser {
  id: string;
  email: string;
  created_at: WireTime;
  email_verified: boolean;
  /** False for a passkey-only account (ADR 0016). Absent from a server before it: true. */
  has_password?: boolean;
}

/** store.Project inside a membership (not api.Project: it has no role of its own). */
export interface WireMembershipProject {
  id: string;
  name: string;
  plan_tier: string;
  created_at: WireTime;
}

/** store.Membership */
export interface WireMembership {
  project: WireMembershipProject;
  role: WireRole;
}

/** The cloud's /me body. The relay answers `{"auth":…}` instead; that body is rejected here. */
export interface WireMeResponse {
  user: WireUser;
  projects: WireMembership[];
  /** How many passkeys the account has (ADR 0016). Absent from a server before it: 0. */
  passkey_count?: number;
  /**
   * The account's plan and how many projects it owns of how many it may own (#249). All three are
   * absent from a server before it.
   */
  account_tier?: string;
  owned_projects?: number;
  max_owned_projects?: number;
}

function isWireUser(v: unknown): v is WireUser {
  return isObj(v) && isNonEmpty(v.id) && isStr(v.email) && isTime(v.created_at) && isBool(v.email_verified) && isOpt(isBool)(v.has_password);
}

/** One entry of /me's projects; POST /projects answers with one too. */
export function isWireMembership(v: unknown): v is WireMembership {
  if (!isObj(v) || !isStr(v.role) || !isObj(v.project)) return false;
  const p = v.project;
  return isNonEmpty(p.id) && isStr(p.name) && isStr(p.plan_tier) && isTime(p.created_at);
}

export function isWireMeResponse(v: unknown): v is WireMeResponse {
  return (
    isObj(v) && isWireUser(v.user) && isArrayOf(isWireMembership)(v.projects) && isOpt(isCount)(v.passkey_count) &&
    isOpt(isStr)(v.account_tier) && isOpt(isCount)(v.owned_projects) && isOpt(isCount)(v.max_owned_projects)
  );
}

/* ───────── Project lifecycle (cloud, #249: /api/v1/projects and /projects/{id}) ───────── */

/** What the project's plan allows; the retentions are whole days. */
export interface WireProjectLimits {
  max_agents: number;
  /** Counts the owner and the pending invitations. */
  max_members: number;
  max_analytics_apps: number;
  /** Per analytics app and UTC day. */
  analytics_daily_events: number;
  analytics_retention_days: number;
  analytics_rollup_retention_days: number;
}

/** GET and PATCH /projects/{id}. */
export interface WireProjectDetails extends WireMembership {
  /** The caller's account pays for the project: its plan sets the limits. */
  billing_owner: boolean;
  limits: WireProjectLimits;
}

/** GET /projects/{id}/deletion. */
export interface WireProjectDeletionPreview {
  project: { id: string; name: string };
  /** Emails of the members who would lose the project. */
  other_members: string[];
  pending_invitations: number;
  agents: number;
  sources: number;
  sinks: number;
  analytics_apps: number;
}

/** 409 of DELETE /projects/{id} without `delete_shared`: the envelope plus the other members. */
export interface WireProjectSharedConflict extends WireErrorResponse {
  other_members: string[];
}

function isWireProjectLimits(v: unknown): v is WireProjectLimits {
  return (
    isObj(v) && isCount(v.max_agents) && isCount(v.max_members) && isCount(v.max_analytics_apps) &&
    isCount(v.analytics_daily_events) && isCount(v.analytics_retention_days) && isCount(v.analytics_rollup_retention_days)
  );
}

export function isWireProjectDetails(v: unknown): v is WireProjectDetails {
  return isObj(v) && isWireMembership(v) && isBool(v.billing_owner) && isWireProjectLimits(v.limits);
}

export function isWireProjectDeletionPreview(v: unknown): v is WireProjectDeletionPreview {
  return (
    isObj(v) && isObj(v.project) && isNonEmpty(v.project.id) && isStr(v.project.name) && isStrArray(v.other_members) &&
    isCount(v.pending_invitations) && isCount(v.agents) && isCount(v.sources) && isCount(v.sinks) && isCount(v.analytics_apps)
  );
}

export function isWireProjectSharedConflict(v: unknown): v is WireProjectSharedConflict {
  return isObj(v) && isStrArray(v.other_members) && parseWireError(v)?.code === 'conflict';
}

/* ───────── Passkeys (cloud, ADR 0016: cloud/internal/api/passkey.go) ───────── */

const isCount = (v: unknown): v is number => isInt(v) && (v as number) >= 0;

/** store.PasskeyIcon: a security key, or a device or password manager. */
export type WirePasskeyIcon = 'device' | 'key' | (string & {});

/** store.Passkey, an item of GET /api/v1/account/passkeys. Never the key material. */
export interface WirePasskey {
  id: string;
  label: string;
  icon: WirePasskeyIcon;
  created_at: WireTime;
  last_used_at: WireTime | null;
  backup_eligible: boolean;
  backup_state: boolean;
  clone_warning: boolean;
  /** The caller's session signed in with this passkey. */
  current: boolean;
}

export function isWirePasskey(v: unknown): v is WirePasskey {
  return isObj(v) && isNonEmpty(v.id) && isStr(v.label) && isStr(v.icon) && isTime(v.created_at) && isNullable(isTime)(v.last_used_at) &&
    isBool(v.backup_eligible) && isBool(v.backup_state) && isBool(v.clone_warning) && isBool(v.current);
}

export const isWirePasskeysResponse: (b: unknown) => b is { passkeys: WirePasskey[] } = envelope('passkeys', isWirePasskey);

/** 200 of a rename, 201 of an add finish. */
export function isWirePasskeyResponse(v: unknown): v is { passkey: WirePasskey } {
  return isObj(v) && isWirePasskey(v.passkey);
}

/** 200 of DELETE /api/v1/account/passkeys/{id}. */
export function isWireDeletePasskeyResponse(v: unknown): v is { signed_out: boolean } {
  return isObj(v) && isBool(v.signed_out);
}

/**
 * Every ceremony begin: {"challenge_id","options"}, where options is the argument of
 * navigator.credentials.create or .get ({"publicKey":{...}}). The publicKey members are checked
 * only as far as this client decodes them; the browser checks the rest.
 */
export interface WireCeremonyBegin<P> {
  challenge_id: string;
  options: { publicKey: P };
}

const isDescriptorList = (v: unknown) =>
  v === undefined || v === null || (Array.isArray(v) && v.every((c) => isObj(c) && isStr(c.type) && isStr(c.id)));

export function isWireCreationBegin(v: unknown): v is WireCeremonyBegin<CreationOptionsJSON> {
  if (!isObj(v) || !isNonEmpty(v.challenge_id) || !isObj(v.options) || !isObj(v.options.publicKey)) return false;
  const pk = v.options.publicKey;
  return isNonEmpty(pk.challenge) && isObj(pk.rp) && isObj(pk.user) && isNonEmpty(pk.user.id) && Array.isArray(pk.pubKeyCredParams) &&
    isDescriptorList(pk.excludeCredentials);
}

export function isWireRequestBegin(v: unknown): v is WireCeremonyBegin<RequestOptionsJSON> {
  if (!isObj(v) || !isNonEmpty(v.challenge_id) || !isObj(v.options) || !isObj(v.options.publicKey)) return false;
  const pk = v.options.publicKey;
  return isNonEmpty(pk.challenge) && isDescriptorList(pk.allowCredentials);
}

/** api.PasskeyProof: a finished re-authentication, sent with the action it confirms. */
export interface WirePasskeyProof {
  challenge_id: string;
  response: CredentialJSON;
}

/* ───────── Team (cloud members and invitations, ADR 0005 "Invitations") ───────── */

/** store.Member: GET …/members answers a bare array of these; PATCH …/members/{id} one. */
export interface WireMember {
  user_id: string;
  email: string;
  role: WireRole;
  created_at: WireTime;
}

/** store.Invitation (owner view): GET …/invitations `{"invitations":[…]}`, POST answers one. */
export interface WireInvitation {
  id: string;
  email: string;
  role: WireRole;
  invited_by: string | null;
  created_at: WireTime;
  expires_at: WireTime;
}

/** store.ReceivedInvitation: GET /api/v1/invitations `{"invitations":[…]}`. */
export interface WireReceivedInvitation {
  id: string;
  project: { id: string; name: string };
  role: WireRole;
  invited_by_email: string | null;
  expires_at: WireTime;
}

export function isWireMember(v: unknown): v is WireMember {
  return isObj(v) && isNonEmpty(v.user_id) && isStr(v.email) && isStr(v.role) && isTime(v.created_at);
}

export const isWireMembersResponse = isArrayOf(isWireMember);

export function isWireInvitation(v: unknown): v is WireInvitation {
  return (
    isObj(v) && isNonEmpty(v.id) && isStr(v.email) && isStr(v.role) && isNullable(isNonEmpty)(v.invited_by) &&
    isTime(v.created_at) && isTime(v.expires_at)
  );
}

function isWireReceivedInvitation(v: unknown): v is WireReceivedInvitation {
  return (
    isObj(v) && isNonEmpty(v.id) && isObj(v.project) && isNonEmpty(v.project.id) && isStr(v.project.name) &&
    isStr(v.role) && isNullable(isStr)(v.invited_by_email) && isTime(v.expires_at)
  );
}

/** store.InviteTokenInfo: POST /api/v1/auth/invite/inspect (#244). Unknown kinds pass. */
export interface WireInviteInfo {
  email: string;
  kind: string;
  existing_account: boolean;
}

export function isWireInviteInfo(v: unknown): v is WireInviteInfo {
  return isObj(v) && isNonEmpty(v.email) && isNonEmpty(v.kind) && isBool(v.existing_account);
}

export const isWireInvitationsResponse: (b: unknown) => b is { invitations: WireInvitation[] } = envelope('invitations', isWireInvitation);
export const isWireReceivedInvitationsResponse: (b: unknown) => b is { invitations: WireReceivedInvitation[] } = envelope(
  'invitations',
  isWireReceivedInvitation,
);

/* ───────── Account deletion (cloud ADR 0007, public/pkg/api/account_delete.go) ───────── */

/** api.ProjectName */
export interface WireProjectName {
  id: string;
  name: string;
}

/** api.TransferredProject: `new_owner_email` is omitted when the caller cannot see the members. */
export interface WireTransferredProject {
  id: string;
  name: string;
  new_owner_email?: string;
}

/** api.SharedProject: other members' emails in join order. */
export interface WireSharedProject {
  id: string;
  name: string;
  other_members: string[];
}

/** api.LeftMembership: `owner_email` only when the caller is the project's only owner. */
export interface WireLeftMembership {
  project_id: string;
  project_name: string;
  role: WireRole;
  owner_email?: string;
}

/** api.AccountDeletionPreview, the body of GET /api/v1/me/deletion. Every list is [] when empty. */
export interface WireAccountDeletionPreview {
  deleted_projects: WireProjectName[];
  transferred_projects: WireTransferredProject[];
  shared_projects: WireSharedProject[];
  left_memberships: WireLeftMembership[];
}

/** api.DeleteAccountRequest, the body of DELETE /api/v1/me. */
export interface WireDeleteAccountRequest {
  /** Omitted when a passkey confirms the deletion (never both). */
  current_password?: string;
  confirm_email: string;
  /** Exactly the shared projects the user confirmed; any other set than the server's is a 409. */
  delete_shared_project_ids: string[];
  /** Cloud, ADR 0016: a fresh passkey re-authentication instead of the password. */
  passkey?: WirePasskeyProof;
}

/** api.DeleteAccountConflict: the 409 envelope plus the shared projects there are now, possibly none. */
export interface WireDeleteAccountConflict extends WireErrorResponse {
  shared_projects: WireSharedProject[];
}

/** An omitempty string: absent, or a string. */
const isOptStr = (v: unknown): v is string | undefined => v === undefined || isStr(v);

const isWireProjectName = (v: unknown): v is WireProjectName => isObj(v) && isNonEmpty(v.id) && isStr(v.name);

const isWireTransferredProject = (v: unknown): v is WireTransferredProject =>
  isObj(v) && isNonEmpty(v.id) && isStr(v.name) && isOptStr(v.new_owner_email);

export const isWireSharedProject = (v: unknown): v is WireSharedProject =>
  isObj(v) && isNonEmpty(v.id) && isStr(v.name) && isStrArray(v.other_members);

const isWireLeftMembership = (v: unknown): v is WireLeftMembership =>
  isObj(v) && isNonEmpty(v.project_id) && isStr(v.project_name) && isStr(v.role) && isOptStr(v.owner_email);

export function isWireAccountDeletionPreview(v: unknown): v is WireAccountDeletionPreview {
  return (
    isObj(v) &&
    isArrayOf(isWireProjectName)(v.deleted_projects) &&
    isArrayOf(isWireTransferredProject)(v.transferred_projects) &&
    isArrayOf(isWireSharedProject)(v.shared_projects) &&
    isArrayOf(isWireLeftMembership)(v.left_memberships)
  );
}

export function isWireDeleteAccountConflict(v: unknown): v is WireDeleteAccountConflict {
  return isObj(v) && parseWireError(v)?.code === 'conflict' && isArrayOf(isWireSharedProject)(v.shared_projects);
}

/* ───────── Sinks (cloud only, ADR 0011; store.Sink + public/pkg/api sinks.go, sinkstatus.go) ───────── */

/** api.SinkErrorKind. Unknown kinds pass the guard (a newer server) and get a generic text. */
export type WireSinkErrorKind = string;

/** api.SinkLastError */
export interface WireSinkLastError {
  at: WireTime;
  kind: WireSinkErrorKind;
}

/** api.SinkStatus: every field is omitted when unset; a sink that never delivered sends {}. */
export interface WireSinkStatus {
  last_delivered_at?: WireTime;
  last_error?: WireSinkLastError;
  held_until?: WireTime;
}

/** store.TelegramInfo: bot_token is redacted ("••••" + last 4, or "" when the config did not open). */
export interface WireTelegramSinkInfo {
  chat_id: number;
  bot_token: string;
}

/** api.WebhookSinkInfo: secret is redacted. */
export interface WireWebhookSinkInfo {
  url: string;
  secret: string;
}

/** api.SMTPSinkInfo: password is "••••" when one is set, "" without one. */
export interface WireSMTPSinkInfo {
  host: string;
  port: number;
  tls: string;
  username: string;
  password: string;
  from: string;
}

/** api.EmailSinkInfo as the sinks API shows it (member_count is the export's, never here). */
export interface WireEmailSinkInfo {
  transport: string;
  members?: string[];
  to?: string[];
  smtp?: WireSMTPSinkInfo;
}

/** A push sink's priority per severity. */
export interface WireSinkPriorities {
  info: number;
  warn: number;
  critical: number;
}

/** ntfy block: token is redacted, "" (or absent) when none is stored. */
export interface WireNtfySinkInfo {
  server_url: string;
  topic: string;
  token?: string;
  priorities: WireSinkPriorities;
}

/** Gotify block: app_token is redacted. */
export interface WireGotifySinkInfo {
  server_url: string;
  app_token?: string;
  priorities: WireSinkPriorities;
}

export interface WirePushoverEmergency {
  retry_sec: number;
  expire_sec: number;
}

/** Pushover block: keys are redacted; emergency is null or absent when off. */
export interface WirePushoverSinkInfo {
  user_key?: string;
  api_token?: string;
  device?: string;
  priorities: WireSinkPriorities;
  emergency?: WirePushoverEmergency | null;
}

/** store.Sink: exactly the block of `type` is set. `secret` only in create and rotate-secret answers. */
export interface WireSink {
  id: string;
  type: string;
  name: string;
  route_tags: string[];
  enabled: boolean;
  min_severity: WireSeverity;
  telegram?: WireTelegramSinkInfo;
  webhook?: WireWebhookSinkInfo;
  email?: WireEmailSinkInfo;
  ntfy?: WireNtfySinkInfo;
  gotify?: WireGotifySinkInfo;
  pushover?: WirePushoverSinkInfo;
  created_at: WireTime;
  status: WireSinkStatus;
  secret?: string;
}

/** api.RelaySink (relaysinks.go): a sink of the relay's config file. It names no target. */
export interface WireRelaySink {
  id: string;
  type: string;
  name: string;
  route_tags: string[];
  fallback?: boolean;
  min_severity: string;
  status: WireSinkStatus;
}

/** api.SinkTestResult, the 200 body of POST .../sinks/{id}/test. */
export interface WireSinkTestResult {
  result: WireSinkErrorKind;
  at: WireTime;
  held_until?: WireTime;
}

function isWireSinkStatus(v: unknown): v is WireSinkStatus {
  return (
    isObj(v) && isOpt(isTime)(v.last_delivered_at) && isOpt(isTime)(v.held_until) &&
    isOpt((e: unknown): e is WireSinkLastError => isObj(e) && isTime(e.at) && isNonEmpty(e.kind))(v.last_error)
  );
}

const isWireTelegramSinkInfo = (v: unknown): v is WireTelegramSinkInfo => isObj(v) && isInt(v.chat_id) && isStr(v.bot_token);
const isWireWebhookSinkInfo = (v: unknown): v is WireWebhookSinkInfo => isObj(v) && isStr(v.url) && isStr(v.secret);
const isWireSMTPSinkInfo = (v: unknown): v is WireSMTPSinkInfo =>
  isObj(v) && isStr(v.host) && isInt(v.port) && isStr(v.tls) && isStr(v.username) && isStr(v.password) && isStr(v.from);
const isWireEmailSinkInfo = (v: unknown): v is WireEmailSinkInfo =>
  isObj(v) && isStr(v.transport) && isOpt(isStrArray)(v.members) && isOpt(isStrArray)(v.to) && isOpt(isWireSMTPSinkInfo)(v.smtp);

const isWireSinkPriorities = (v: unknown): v is WireSinkPriorities => isObj(v) && isInt(v.info) && isInt(v.warn) && isInt(v.critical);
const isWireNtfySinkInfo = (v: unknown): v is WireNtfySinkInfo =>
  isObj(v) && isStr(v.server_url) && isStr(v.topic) && isOpt(isStr)(v.token) && isWireSinkPriorities(v.priorities);
const isWireGotifySinkInfo = (v: unknown): v is WireGotifySinkInfo =>
  isObj(v) && isStr(v.server_url) && isOpt(isStr)(v.app_token) && isWireSinkPriorities(v.priorities);
const isWirePushoverEmergency = (v: unknown): v is WirePushoverEmergency => isObj(v) && isInt(v.retry_sec) && isInt(v.expire_sec);
const isWirePushoverSinkInfo = (v: unknown): v is WirePushoverSinkInfo =>
  isObj(v) && isOpt(isStr)(v.user_key) && isOpt(isStr)(v.api_token) && isOpt(isStr)(v.device) && isWireSinkPriorities(v.priorities) &&
  isOpt(isNullable(isWirePushoverEmergency))(v.emergency);

export function isWireSink(v: unknown): v is WireSink {
  return (
    isObj(v) && isNonEmpty(v.id) && isNonEmpty(v.type) && isStr(v.name) && isStrArray(v.route_tags) && isBool(v.enabled) &&
    isStr(v.min_severity) && isTime(v.created_at) && isWireSinkStatus(v.status) && isOpt(isStr)(v.secret) &&
    isOpt(isWireTelegramSinkInfo)(v.telegram) && isOpt(isWireWebhookSinkInfo)(v.webhook) && isOpt(isWireEmailSinkInfo)(v.email) &&
    isOpt(isWireNtfySinkInfo)(v.ntfy) && isOpt(isWireGotifySinkInfo)(v.gotify) && isOpt(isWirePushoverSinkInfo)(v.pushover)
  );
}

/** GET .../sinks answers a bare array (not an envelope). */
export const isWireSinksResponse = isArrayOf(isWireSink);

function isWireRelaySink(v: unknown): v is WireRelaySink {
  return (
    isObj(v) && isNonEmpty(v.id) && isNonEmpty(v.type) && isStr(v.name) && isStrArray(v.route_tags) && isOpt(isBool)(v.fallback) &&
    isStr(v.min_severity) && isWireSinkStatus(v.status)
  );
}

/** The relay's GET .../sinks, a bare array too. */
export const isWireRelaySinksResponse = isArrayOf(isWireRelaySink);

export function isWireSinkTestResult(v: unknown): v is WireSinkTestResult {
  return isObj(v) && isNonEmpty(v.result) && isTime(v.at) && isOpt(isTime)(v.held_until);
}

/* ───────── Browser sessions (ADR 0003 "Browser sessions") ───────── */

/** api.ServerKind */
export type WireServerKind = 'relay' | 'cloud';
/** api.LoginMethod: which credentials POST /api/v1/auth/login takes. */
export type WireLoginMethod = 'admin_token' | 'password';

/** api.ServerInfo, the body of the unauthenticated GET /api/v1/server. */
export interface WireServerInfo {
  kind: WireServerKind;
  login: WireLoginMethod;
  api_version: number;
  /**
   * The sink types this server can create over its API, sorted (the cloud's sink registry).
   * Omitted when it creates none: the relay's sinks live in its config file.
   */
  sink_types?: string[];
  /** True when the server offers anonymous game analytics (ADR 0015): the cloud. Omitted by the relay. */
  analytics?: boolean;
  /** True when the server offers passkeys for accounts (ADR 0016). Omitted otherwise (the relay). */
  passkeys?: boolean;
  /** True when accounts may be passkey-only: passkey sign-up and removing a password (ADR 0016). */
  passwordless_signup?: boolean;
}

/**
 * An unknown kind or login method is rejected: the SPA cannot pick a login form for it, so it
 * shows the "can't reach the server" screen instead of guessing.
 */
export function isWireServerInfo(v: unknown): v is WireServerInfo {
  return isObj(v) && (v.kind === 'relay' || v.kind === 'cloud') && (v.login === 'admin_token' || v.login === 'password') && isInt(v.api_version) &&
    (v.sink_types === undefined || isStrArray(v.sink_types)) && isOpt(isBool)(v.analytics) &&
    isOpt(isBool)(v.passkeys) && isOpt(isBool)(v.passwordless_signup);
}

/** Reads `{"error":{"code","message","field?"}}`; null for anything else. */
export function parseWireError(body: unknown): { code: ApiErrorCode; message: string; field?: string } | null {
  if (!isObj(body) || !isObj(body.error)) return null;
  const e = body.error;
  return {
    code: toApiErrorCode(e.code),
    message: isStr(e.message) ? e.message : '',
    ...(isNonEmpty(e.field) ? { field: e.field } : {}),
  };
}
