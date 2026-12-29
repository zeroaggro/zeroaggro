import type { Issue, Severity } from '../api/types';

export const SEVERITY_ORDER: readonly Severity[] = ['critical', 'warn', 'info'];
const RANK: Record<Severity, number> = { critical: 0, warn: 1, info: 2 };

/** Overall state of a set of open issues: worst severity, or "ok" when none. */
export type HealthState = Severity | 'ok';

/** Short key used by CSS classes and the brand dot (`sev-crit`, `data-state="crit"`). */
export type SeverityKey = 'crit' | 'warn' | 'info';
export type StateKey = SeverityKey | 'ok';

/**
 * Maps any value to a known severity. Unknown values from the API are treated as "info", so
 * lookups keyed by severity never throw or yield undefined.
 */
export function normalizeSeverity(s: string): Severity {
  return Object.hasOwn(RANK, s) ? (s as Severity) : 'info';
}

export function severityKey(s: Severity): SeverityKey {
  const n = normalizeSeverity(s);
  return n === 'critical' ? 'crit' : n;
}
export function stateKey(s: HealthState): StateKey {
  return s === 'ok' ? 'ok' : severityKey(s);
}

export function compareSeverity(a: Severity, b: Severity): number {
  return RANK[normalizeSeverity(a)] - RANK[normalizeSeverity(b)];
}

/** Stable sort, critical → warn → info. Returns a new array. */
export function sortBySeverity<T extends Pick<Issue, 'severity'>>(issues: readonly T[]): T[] {
  return issues
    .map((issue, i) => ({ issue, i }))
    .sort((a, b) => compareSeverity(a.issue.severity, b.issue.severity) || a.i - b.i)
    .map((x) => x.issue);
}

export function worstSeverity(issues: readonly Pick<Issue, 'severity'>[]): HealthState {
  let worst: HealthState = 'ok';
  for (const { severity } of issues) {
    const s = normalizeSeverity(severity);
    if (worst === 'ok' || compareSeverity(s, worst) < 0) worst = s;
  }
  return worst;
}

export type SeverityCounts = Record<Severity, number>;

export function countBySeverity(issues: readonly Pick<Issue, 'severity'>[]): SeverityCounts {
  const c: SeverityCounts = { critical: 0, warn: 0, info: 0 };
  for (const i of issues) c[normalizeSeverity(i.severity)]++;
  return c;
}
