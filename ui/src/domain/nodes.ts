import type { NodeDisk, NodeFolder, NodeHeartbeat } from '../api/types';
import { formatAgo, formatWhen, percent, toMs } from './format';

const HOUR = 3_600_000;

export function diskPercent(d: Pick<NodeDisk, 'used_bytes' | 'total_bytes'>): number {
  return percent(d.used_bytes, d.total_bytes);
}

export function diskWarning(d: NodeDisk): string | null {
  if (d.warn_pct === null || diskPercent(d) < d.warn_pct) return null;
  let s = `Above ${d.warn_pct}% warn threshold`;
  if (d.full_in_days !== null) {
    s += d.full_in_days >= 14 ? ` · full in ~${Math.round(d.full_in_days / 7)} weeks` : ` · full in ~${Math.round(d.full_in_days)} days`;
  }
  return s;
}

/** Each folder's share of the listed folders' total, for the meter. */
export function folderShares(folders: readonly NodeFolder[]): number[] {
  const total = folders.reduce((a, f) => a + f.size_bytes, 0);
  return folders.map((f) => percent(f.size_bytes, total));
}

export function heartbeatLast(hb: NodeHeartbeat, now: number): string {
  const ms = toMs(hb.last_seen_at);
  if (ms === null) return 'never';
  return now - ms < HOUR ? `last ${formatAgo(ms, now)}` : `last ping ${formatWhen(ms, now, { today: false })}`;
}

export function heartbeatNext(hb: NodeHeartbeat, now: number): string | null {
  const ms = toMs(hb.next_due_at);
  return ms === null ? null : `next due ${formatWhen(ms, now, { today: false })}`;
}

/** Missed or late beats in the history; 0 without history. */
export function missedBeats(hb: NodeHeartbeat): number {
  return (hb.history ?? []).filter((b) => b !== 'ok').length;
}

/** Status-dot class of a heartbeat row: '' (ok), 'late', 'miss', or 'never' before the first beat. */
export function heartbeatStateClass(hb: Pick<NodeHeartbeat, 'state'>): '' | 'late' | 'miss' | 'never' {
  return hb.state === null ? 'never' : hb.state === 'ok' ? '' : hb.state;
}
