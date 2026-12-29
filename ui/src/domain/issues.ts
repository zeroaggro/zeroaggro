import type { Issue, Node, Source, SourceType } from '../api/types';
import { toMs } from './format';
import { compareSeverity, countBySeverity, sortBySeverity } from './severity';

/** Routes always offered in the route filter (mockup order); routes seen in data are appended. */
export const DEFAULT_ROUTES: readonly string[] = ['ops', 'home', 'game'];

export type RouteFilter = 'all' | string;

export interface IssueFilter {
  route: RouteFilter;
  source: SourceType | null;
}

export const EMPTY_FILTER: Readonly<IssueFilter> = Object.freeze({ route: 'all', source: null });

/** Resolves an issue's source kind through the project's sources. */
export type SourceTypeOf = (issue: Pick<Issue, 'source_id'>) => SourceType | null;

export function sourceTypeResolver(sources: readonly Source[]): SourceTypeOf {
  const byId = new Map(sources.map((s) => [s.id, s.type]));
  return (issue) => byId.get(issue.source_id) ?? null;
}

/**
 * Row key for lists that can hold several occurrences of one issue (resolved history): the id
 * stays stable across resolve and reopen, the occurrence's first_seen_at does not. Uses the exact
 * first_seen_at string the server returned (ADR 0003: never re-format it).
 */
export function occurrenceKey(issue: Pick<Issue, 'id' | 'first_seen_at'>): string {
  return `${issue.id}@${issue.first_seen_at}`;
}

export function primaryRoute(issue: Pick<Issue, 'route_tags'>): string | null {
  return issue.route_tags[0] ?? null;
}

export function matchesRoute(issue: Pick<Issue, 'route_tags'>, route: RouteFilter): boolean {
  return route === 'all' || issue.route_tags.includes(route);
}

/** Applies the route + source filter and orders critical → warn → info. */
export function filterIssues<T extends Issue>(issues: readonly T[], filter: IssueFilter, sourceTypeOf: SourceTypeOf): T[] {
  return sortBySeverity(
    issues.filter((i) => matchesRoute(i, filter.route) && (!filter.source || sourceTypeOf(i) === filter.source)),
  );
}

export function routeOptions(issues: readonly Pick<Issue, 'route_tags'>[]): string[] {
  const out = [...DEFAULT_ROUTES];
  for (const i of issues) for (const r of i.route_tags) if (!out.includes(r)) out.push(r);
  return out;
}

export function countByRoute(issues: readonly Pick<Issue, 'route_tags'>[], route: RouteFilter): number {
  return issues.filter((i) => matchesRoute(i, route)).length;
}

export function countBySourceType(issues: readonly Issue[], type: SourceType, sourceTypeOf: SourceTypeOf): number {
  return issues.filter((i) => sourceTypeOf(i) === type).length;
}

/**
 * Issues that belong to a node: those of a source bound to it (ADR 0003 `node.sources`, which
 * includes its Dead-Man's-Switch source), or, for fixture data, whose drilldown points at it.
 */
export function issuesForNode<T extends Issue>(issues: readonly T[], node: Pick<Node, 'id' | 'sources'>): T[] {
  return issues.filter((i) => node.sources.includes(i.source_id) || i.ui_meta?.node_id === node.id);
}

/** The node an issue drills down to, if any. */
export function nodeForIssue<N extends Pick<Node, 'id' | 'sources'>>(issue: Issue, nodes: readonly N[]): N | null {
  return nodes.find((n) => n.sources.includes(issue.source_id)) ?? nodes.find((n) => n.id === issue.ui_meta?.node_id) ?? null;
}

/** Most recently resolved first (compared by parsed instant, never by re-formatted strings). */
export function sortResolved<T extends Pick<Issue, 'resolved_at'>>(issues: readonly T[]): T[] {
  return [...issues].sort((a, b) => (toMs(b.resolved_at) ?? 0) - (toMs(a.resolved_at) ?? 0));
}

/** api.CompareOpenIssues: severity descending, then first_seen_at ascending (by instant), then id. */
export function compareOpenIssues(a: Issue, b: Issue): number {
  return (
    compareSeverity(a.severity, b.severity) ||
    (toMs(a.first_seen_at) ?? 0) - (toMs(b.first_seen_at) ?? 0) ||
    (a.id < b.id ? -1 : a.id > b.id ? 1 : 0)
  );
}

/** One entry of HomepageSummary.top (api.HomepageIssue). */
export interface HomepageIssue {
  id: string;
  severity: Issue['severity'];
  title: string;
  source_id: string;
  url: string;
  first_seen_at: string;
}

/** api.Homepage: the body of the relay's GET /api/v1/homepage (ADR 0003), field order included. */
export interface HomepageSummary {
  status: 'zero_aggro' | 'aggro';
  open: number;
  critical: number;
  warn: number;
  info: number;
  top: HomepageIssue[];
  generated_at: string;
}

/** ADR 0003 default for GET /api/v1/homepage?limit=. */
export const HOMEPAGE_DEFAULT_LIMIT = 5;

/** RFC3339 UTC the way Go encodes it: no fractional part when it is zero. */
function rfc3339(ms: number): string {
  return new Date(ms).toISOString().replace(/\.?0+Z$/, 'Z');
}

/** api.BuildHomepage, computed locally from a set of open issues. */
export function homepageSummary(open: readonly Issue[], now: number, limit = HOMEPAGE_DEFAULT_LIMIT): HomepageSummary {
  const counts = countBySeverity(open);
  return {
    status: open.length ? 'aggro' : 'zero_aggro',
    open: open.length,
    critical: counts.critical,
    warn: counts.warn,
    info: counts.info,
    top: [...open]
      .sort(compareOpenIssues)
      .slice(0, limit)
      .map((i) => ({ id: i.id, severity: i.severity, title: i.title, source_id: i.source_id, url: i.url, first_seen_at: i.first_seen_at })),
    generated_at: rfc3339(now),
  };
}
