/** Which part of a metric belongs to an open issue. */
import type { MetricThreshold } from '../api/types';

/**
 * Start index of the trailing run that breaches the threshold (the "open issue window"),
 * or null when the latest samples are fine or the run is a single point.
 */
export function breachWindowStart(values: readonly (number | null)[], threshold: MetricThreshold): number | null {
  const n = values.length;
  if (n < 2) return null;
  // A bucket without samples is not a breach: it ends the run.
  const breached = (v: number | null) => v !== null && (threshold.direction === 'below' ? v < threshold.at : v > threshold.at);
  let start = n;
  while (start > 0 && breached(values[start - 1] ?? null)) start--;
  // A window needs at least two breached samples.
  return n - start >= 2 ? start : null;
}
