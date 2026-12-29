import { describe, expect, it } from 'vitest';
import {
  diskLabels, mapIssue, mapMetrics, mapNode, mapProject, mapSource, metricFormat, metricGroup, metricLabel, nodeKind,
} from '../src/api/map';
import type { WireIssue, WireMetricsResponse, WireNode, WireSource } from '../src/api/wire';
import { adrIssue, adrMetrics, adrNeverSeenNode, adrNode, adrSources } from './adrFixtures';

const node = (over: Partial<WireNode> = {}): WireNode => ({ ...(adrNode() as WireNode), ...over });

describe('mapProject', () => {
  it('maps what the API sends and nulls what it lacks', () => {
    expect(mapProject({ id: 'home', name: 'Home', role: 'editor' })).toEqual({
      id: 'home', name: 'Home', role: 'editor', members: null, node_count: null, source_count: null, relay_url: null,
      metric_ranges: ['1h', '6h', '24h'],
    });
  });
  it('takes the ranges the plan allows, shortest first, without ones it does not know', () => {
    const w = { id: 'p', name: 'P', role: 'owner', allowed_metric_ranges: ['7d', '1h', '6h', '24h', '3y'] };
    expect(mapProject(w).metric_ranges).toEqual(['1h', '6h', '24h', '7d']);
  });
  it('falls back to the least-privileged role for an unknown role', () => {
    expect(mapProject({ id: 'p', name: 'P', role: 'superuser' }).role).toBe('viewer');
  });
});

describe('mapIssue', () => {
  it('keeps the server time strings byte-for-byte and copies route_tags', () => {
    const w = adrIssue() as WireIssue;
    const v = mapIssue(w);
    expect(v.first_seen_at).toBe('2026-12-11T10:00:00.123456Z');
    expect(v.route_tags).toEqual(['ops']);
    expect(v.route_tags).not.toBe(w.route_tags);
  });
});

describe('mapNode', () => {
  it('maps a never_seen node with all nulls without inventing data', () => {
    const v = mapNode(adrNeverSeenNode() as WireNode);
    expect(v).toMatchObject({
      id: 'new-01', name: 'new-01', kind: '', status: 'never_seen', last_seen_at: null, next_due_at: null,
      summary: null, token_hint: null, open_issues: 0, worst_severity: null, sources: [], latest: [], disks: [], folders: [],
    });
    expect(v.heartbeats).toEqual([{
      name: 'Agent heartbeat', rule: 'no heartbeat yet', state: null, last_seen_at: null, next_due_at: null, history: null,
    }]);
  });

  it.each([
    ['ok', 'ok'],
    ['late', 'late'],
    ['missing', 'miss'],
  ] as const)('maps status %s to heartbeat state %s with the DMS rule', (status, state) => {
    const [hb] = mapNode(node({ status })).heartbeats;
    expect(hb).toMatchObject({ state, rule: 'every 60s · critical after 3 missed', history: null });
  });

  it('derives kind and summary from the node fields and latest samples', () => {
    // The version is the badge's (node.agent_version), never repeated in kind.
    expect(nodeKind({ os: 'linux', arch: 'amd64' })).toBe('Linux amd64');
    expect(nodeKind({ os: 'plan9', arch: '' })).toBe('plan9');
    expect(mapNode(node())).toMatchObject({ kind: 'Linux amd64', agent_version: '0.1.0', update: null });
    const v = mapNode(node({
      latest: [
        { source_id: 'nas-01/host', metric_name: 'cpu_usage_percent', time: '2026-12-11T13:59:30Z', value: 8.6 },
        { source_id: 'nas-01/host', metric_name: 'memory_usage_percent', time: '2026-12-11T13:59:30Z', value: 61.2 },
      ],
    }));
    expect(v.summary).toBe('CPU 9% · RAM 61%');
    expect(v.open_issues).toBe(2);
    expect(v.worst_severity).toBe('critical');
    expect(mapNode(node({ name: '' })).name).toBe('nas-01');
  });

  it('builds disks from used/total pairs per source and mount, and folders from size samples', () => {
    const t = '2026-12-11T13:59:30Z';
    const v = mapNode(node({
      latest: [
        { source_id: 'nas-01/disk', metric_name: 'disk_root_used_bytes', time: t, value: 40e9 },
        { source_id: 'nas-01/disk', metric_name: 'disk_root_total_bytes', time: t, value: 100e9 },
        { source_id: 'nas-01/disk', metric_name: 'disk_root_usage_percent', time: t, value: 40 },
        // A lone total without used is not a disk the UI can draw.
        { source_id: 'nas-01/disk', metric_name: 'disk_data_total_bytes', time: t, value: 2e12 },
        { source_id: 'nas-01/folders', metric_name: 'folder_backups_size_bytes', time: t, value: 5e9 },
      ],
    }));
    expect(v.disks).toEqual([{ key: 'nas-01/disk\u0000root', mount: 'root', used_bytes: 40e9, total_bytes: 100e9, warn_pct: null, full_in_days: null }]);
    expect(v.folders).toEqual([{ path: 'backups', size_bytes: 5e9, delta_7d_bytes: null }]);
  });

  it('shows hashed disk slugs without the hash, keeping the full slug in the key', () => {
    const t = '2026-12-11T13:59:30Z';
    const disk = (slug: string, used: number) => [
      { source_id: 'nas-01/disk', metric_name: `disk_${slug}_used_bytes`, time: t, value: used },
      { source_id: 'nas-01/disk', metric_name: `disk_${slug}_total_bytes`, time: t, value: 100 },
    ];
    const v = mapNode(node({ latest: [...disk('root', 1), ...disk('mnt_backup_1__4cbb2ee7', 2)] }));
    expect(v.disks.map((d) => [d.key, d.mount])).toEqual([
      ['nas-01/disk\u0000root', 'root'],
      ['nas-01/disk\u0000mnt_backup_1__4cbb2ee7', 'mnt_backup_1'],
    ]);
  });

  it('keeps the hash for disks whose stripped names would collide on the node', () => {
    const t = '2026-12-11T13:59:30Z';
    const disk = (slug: string) => [
      { source_id: 'nas-01/disk', metric_name: `disk_${slug}_used_bytes`, time: t, value: 1 },
      { source_id: 'nas-01/disk', metric_name: `disk_${slug}_total_bytes`, time: t, value: 2 },
    ];
    const v = mapNode(node({
      latest: [...disk('mnt_a__0123abcd'), ...disk('mnt_a__89abcdef'), ...disk('data'), ...disk('data__deadbeef'), ...disk('mnt_b__4cbb2ee7')],
    }));
    expect(v.disks.map((d) => d.mount)).toEqual(['mnt_a__0123abcd', 'mnt_a__89abcdef', 'data', 'data__deadbeef', 'mnt_b']);
  });
});

describe('diskLabels', () => {
  it('strips only a trailing __ plus 8 lowercase hex characters', () => {
    const slugs = ['root', 'var_lib', 'mnt_backup_1__4cbb2ee7', 'a__4CBB2EE7', 'b__4cbb2ee', 'c__4cbb2ee7f', 'd__4cbb2eeg'];
    expect([...diskLabels(slugs).values()]).toEqual(['root', 'var_lib', 'mnt_backup_1', 'a__4CBB2EE7', 'b__4cbb2ee', 'c__4cbb2ee7f', 'd__4cbb2eeg']);
  });

  it('ignores repeated slugs when checking for collisions', () => {
    expect(diskLabels(['x__0123abcd', 'x__0123abcd']).get('x__0123abcd')).toBe('x');
  });
});

describe('mapMetrics', () => {
  it('keeps null buckets as gaps and derives format, group and label', () => {
    const w = adrMetrics() as WireMetricsResponse;
    w.series.push({ source_id: 'mc/server', metric_name: 'players_online', unit: '', values: Array.from({ length: 120 }, (_, i) => (i % 2 ? 7 : null)) });
    w.series.push({ source_id: 'nas-01/disk', metric_name: 'disk_data_used_bytes', unit: 'bytes', values: Array.from({ length: 120 }, () => 3.2e9) });
    const m = mapMetrics(w);
    expect(m).toMatchObject({ node_id: 'nas-01', range: '1h', resolution: null, start_at: '2026-12-11T13:00:30Z', step_sec: 30 });
    const [cpu, players, disk] = m.series;
    expect(cpu).toMatchObject({ metric: 'nas-01/host:cpu_usage_percent', name: 'CPU', group: 'system', format: 'percent', from_zero: true, threshold: null });
    expect(cpu!.values).toHaveLength(120);
    expect(cpu!.values.slice(0, 2)).toEqual([null, 12.5]);
    expect(players).toMatchObject({ name: 'Players online', group: 'custom', format: 'number', source_label: 'mc/server' });
    expect(players!.values[0]).toBeNull();
    expect(disk).toMatchObject({ name: 'Disk data used', format: 'bytes' });
  });

  it('derives formats, groups and labels from the API unit and agent metric names', () => {
    expect(['percent', 'bytes', 'seconds', 'count', '', 'furlongs'].map(metricFormat)).toEqual(['percent', 'bytes', 'seconds', 'count', 'number', 'number']);
    expect(metricGroup('memory_used_bytes')).toBe('system');
    expect(metricGroup('tps')).toBe('custom');
    expect(metricLabel('memory_usage_percent', 'percent')).toBe('RAM');
    expect(metricLabel('disk_root_usage_percent', 'percent')).toBe('Disk root');
    expect(metricLabel('folder_media_size_bytes', 'bytes')).toBe('Folder media');
    expect(metricLabel('queue_depth', 'count')).toBe('Queue depth');
    expect(metricLabel('disk_mnt_backup_1__4cbb2ee7_usage_percent', 'percent')).toBe('Disk mnt_backup_1');
    expect(metricLabel('disk_mnt_backup_1__4cbb2ee7_used_bytes', 'bytes')).toBe('Disk mnt_backup_1 used');
  });

  it('labels disk series per node, keeping the hash only where stripped names collide', () => {
    const series = (metric_name: string, unit: string) => ({ source_id: 'nas-01/disk', metric_name, unit, values: [1] });
    const m = mapMetrics({
      node_id: 'nas-01', range: '1h', start_at: '2026-12-11T13:00:30Z', step_sec: 30,
      series: [
        series('disk_mnt_a__0123abcd_usage_percent', 'percent'),
        series('disk_mnt_a__89abcdef_usage_percent', 'percent'),
        series('disk_mnt_a__89abcdef_total_bytes', 'bytes'),
        series('disk_mnt_b__4cbb2ee7_used_bytes', 'bytes'),
      ],
    });
    expect(m.series.map((s) => [s.metric, s.name])).toEqual([
      ['nas-01/disk:disk_mnt_a__0123abcd_usage_percent', 'Disk mnt_a__0123abcd'],
      ['nas-01/disk:disk_mnt_a__89abcdef_usage_percent', 'Disk mnt_a__89abcdef'],
      ['nas-01/disk:disk_mnt_a__89abcdef_total_bytes', 'Disk mnt_a__89abcdef total'],
      ['nas-01/disk:disk_mnt_b__4cbb2ee7_used_bytes', 'Disk mnt_b used'],
    ]);
  });
});

describe('mapSource', () => {
  const [disk, dms] = adrSources().sources as WireSource[];

  it('maps a relay source and nulls what the relay does not send', () => {
    expect(mapSource(disk!, 'home')).toEqual({
      id: 'nas-01/disk', project_id: 'home', agent_id: 'nas-01', type: null, name: 'nas-01/disk', description: null,
      runs_on: 'agent on nas-01', interval: null, route_tags: [], enabled: true, receiver_owned: false, auto_claimed: null,
      created_at: '2026-12-10T08:00:00Z', local_only: null, loopback_allowlist: false,
    });
  });

  it('describes the receiver-owned Dead-Man’s-Switch source', () => {
    expect(mapSource(dms!, 'home')).toMatchObject({ runs_on: 'receiver', description: expect.stringContaining('Dead-Man') });
  });

  it('labels relay-local collector sources as collectors, not Dead-Man’s-Switch', () => {
    const owned = (id: string) => mapSource({ ...dms!, id, agent_id: '' }, 'home');
    expect(owned('zeroaggro/collector/backup-mail')).toMatchObject({
      description: 'Collector · backup-mail', runs_on: 'relay', agent_id: null, type: null,
    });
    expect(owned('zeroaggro/collector-health/backup-mail')).toMatchObject({ description: 'Collector health · backup-mail', runs_on: 'relay' });
    expect(owned('zeroaggro/dms/nas-01').description).toContain('Dead-Man');
    expect(owned('zeroaggro/something-new/x')).toMatchObject({ description: 'Created by the receiver', runs_on: 'receiver' });
    for (const id of ['zeroaggro/collector/x', 'zeroaggro/collector-health/x', 'zeroaggro/something-new/x']) {
      expect(owned(id).description).not.toContain('Dead-Man');
    }
  });

  it('uses the additive Cloud fields when present and ignores an unknown type', () => {
    const cloud = mapSource({ ...disk!, agent_id: '', type: 'http', interval_sec: 300, config: { url: 'https://x' }, auto_claimed: true }, 'home');
    expect(cloud).toMatchObject({ type: 'http', interval: 300, auto_claimed: true, agent_id: null, runs_on: null });
    expect(cloud).not.toHaveProperty('config');
    expect(mapSource({ ...disk!, type: 'carrier_pigeon' }, 'home').type).toBeNull();
  });
});
