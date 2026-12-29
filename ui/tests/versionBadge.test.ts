import { mount } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createFixtureApi } from '../src/api/fixture';
import { mapIssue, mapNode, versionSourceId } from '../src/api/map';
import type { Issue, Node } from '../src/api/types';
import { isWireNodesResponse, type WireIssue, type WireNode, type WireUpdateStatus } from '../src/api/wire';
import DeviceRow from '../src/components/devices/DeviceRow.vue';
import { VERSION_KEY, versionBadge } from '../src/domain/version';
import { adrIssue, adrNeverSeenNode, adrNode } from './adrFixtures';
import { createAppRouter } from '../src/router';
import { createMemoryHistory } from 'vue-router';
import { mountApp, resetSingletons, settle } from './helpers';

/** protocol.UpdateStatus with every field set, as the read API encodes it. */
const fullUpdate = (): WireUpdateStatus => ({
  mode: 'notify', channel: 'stable', state: 'available', available_version: 'v1.4.0', security_forced: true,
  last_check_at: '2026-12-11T13:30:00Z', last_error: 'feed_unreachable', rolled_back_from: 'v1.3.0',
});

const wireNode = (update?: unknown): WireNode => ({ ...(adrNode() as WireNode), agent_version: 'v1.2.0', ...(update === undefined ? {} : { update }) }) as WireNode;
const node = (update?: Partial<WireUpdateStatus> | null, over: Partial<WireNode> = {}): Node =>
  mapNode({ ...wireNode(update === null ? undefined : update && { mode: 'notify', state: 'up_to_date', ...update }), ...over });

/** An open issue on the node's version source (public/pkg/fleet keys and titles). */
const verIssue = (severity: string, title: string, agentId = 'nas-01', key: string = VERSION_KEY.outdated): Issue =>
  mapIssue({ ...(adrIssue() as WireIssue), id: `home:${versionSourceId(agentId)}:${key}`, source_id: versionSourceId(agentId), stable_key: key, severity, title });

describe('api.Node.update on the wire (protocol.UpdateStatus)', () => {
  const accepts = (update: unknown) => isWireNodesResponse({ nodes: [wireNode(update)] });

  it('accepts a full status, a minimal one, an absent one and null', () => {
    expect(accepts(fullUpdate())).toBe(true);
    expect(accepts({ mode: 'off', state: 'off' })).toBe(true);
    expect(isWireNodesResponse({ nodes: [adrNode()] })).toBe(true);
    expect(accepts(null)).toBe(true);
    expect(accepts({ ...fullUpdate(), component: 'relay', current_version: 'v1.4.0' })).toBe(true);
  });

  it('passes unknown state, mode and channel strings (open or newer values) and ignores unknown fields', () => {
    expect(accepts({ mode: 'scheduled', channel: 'beta', state: 'rebooting', staged_at: 7 })).toBe(true);
  });

  it('rejects the whole response when one node has a malformed update', () => {
    const bads: Record<string, unknown> = {
      'not an object': 'up_to_date',
      'an array': [],
      'missing mode': { state: 'up_to_date' },
      'missing state': { mode: 'auto' },
      'empty state': { mode: 'auto', state: '' },
      'security_forced not a bool': { ...fullUpdate(), security_forced: 'yes' },
      'last_check_at not RFC3339': { ...fullUpdate(), last_check_at: 'now' },
      'component not a string': { ...fullUpdate(), component: 7 },
      'available_version null': { ...fullUpdate(), available_version: null },
    };
    for (const [why, update] of Object.entries(bads)) {
      expect(isWireNodesResponse({ nodes: [adrNode(), wireNode(update)] }), why).toBe(false);
    }
  });
});

describe('mapNode version fields', () => {
  it('maps the update with omitted fields as empty values, and keeps the version out of kind', () => {
    const v = node({});
    expect(v.agent_version).toBe('v1.2.0');
    expect(v.kind).toBe('Linux amd64');
    expect(v.update).toEqual({
      component: '', current_version: '', mode: 'notify', channel: '', state: 'up_to_date', available_version: '',
      security_forced: false, last_check_at: null, last_error: '', rolled_back_from: '',
    });
    expect(mapNode(wireNode(fullUpdate())).update).toEqual({
      component: '', current_version: '', mode: 'notify', channel: 'stable', state: 'available', available_version: 'v1.4.0',
      security_forced: true, last_check_at: '2026-12-11T13:30:00Z', last_error: 'feed_unreachable', rolled_back_from: 'v1.3.0',
    });
  });

  it('maps an absent or null update to null, and a never-seen node to an empty version', () => {
    expect(node(null).update).toBeNull();
    expect(mapNode(wireNode(null)).update).toBeNull();
    expect(mapNode(adrNeverSeenNode() as WireNode)).toMatchObject({ agent_version: '', update: null, kind: '' });
  });
});

describe('versionBadge', () => {
  it('reads only the node’s own version source and treats info and unknown severities as neutral', () => {
    const other = { ...verIssue('critical', 'x'), source_id: 'nas-01/disk' };
    const elsewhere = verIssue('critical', 'pve-01 is on v0.1.0, current is v1.4.0', 'pve-01');
    expect(versionBadge(node({}), [other, elsewhere])?.tone).toBe('neutral');
    expect(versionBadge(node({}), [verIssue('info', 'i')])?.tone).toBe('neutral');
    expect(versionBadge(node({}), [verIssue('catastrophic', 'i')])?.tone).toBe('neutral');
  });

  it('ignores a resolved issue on the version source', () => {
    const resolved = { ...verIssue('critical', 'NAS is on v1.2.0, security update v1.4.0 required'), status: 'resolved' as const };
    expect(versionBadge(node({}), [resolved])).toEqual({ text: 'v1.2.0', tone: 'neutral', detail: 'v1.2.0', label: 'version v1.2.0, up to date' });
  });

  it.each([
    [VERSION_KEY.outdated, 'warn', 'outdated'],
    [VERSION_KEY.updaterOutdated, 'warn', 'updater outdated'],
    [VERSION_KEY.protocolDeprecated, 'warn', 'protocol deprecated'],
    [VERSION_KEY.protocolRefused, 'critical', 'protocol refused (critical)'],
    [VERSION_KEY.outdated, 'critical', 'outdated (critical)'],
    ['version:something_newer', 'warn', 'version issue'],
    ['version:something_newer', 'critical', 'version issue (critical)'],
  ])('names what the %s issue (%s) is about in the label', (key, severity, words) => {
    expect(versionBadge(node({}), [verIssue(severity, 't', 'nas-01', key)])!.label).toBe(`version v1.2.0, ${words}`);
  });

  it('names the updater’s own outdated binary on a host updater, not the service', () => {
    const updater = node({ component: 'relay', current_version: 'v1.4.0', mode: 'auto' }, { id: 'nas-01', agent_version: 'v0.9.0' });
    const b = versionBadge(updater, [verIssue('warn', 'Updater on nas-01 is on v0.9.0, current is v1.4.0', 'nas-01', VERSION_KEY.updaterOutdated)]);
    expect(b).toEqual({
      text: 'relay v1.4.0', tone: 'warn', detail: 'relay v1.4.0 · Updater on nas-01 is on v0.9.0, current is v1.4.0 · updater v0.9.0',
      label: 'relay version v1.4.0, updater outdated',
    });
  });

  it('claims nothing from issues while they are unknown (loading or failed), but keeps the agent’s own report', () => {
    expect(versionBadge(node({}), null)).toEqual({ text: 'v1.2.0', tone: 'neutral', detail: 'v1.2.0', label: 'version v1.2.0' });
    expect(versionBadge(node({ state: 'error', security_forced: true, available_version: 'v1.4.0' }), null)).toEqual({
      text: 'v1.2.0', tone: 'crit', detail: 'v1.2.0 · security update v1.4.0 · update failed',
      label: 'version v1.2.0, security update required; update failed',
    });
    expect(versionBadge(node({ state: 'rolled_back', rolled_back_from: 'v1.3.0' }), null)).toMatchObject({ tone: 'warn' });
    const updater = node({ component: 'relay', current_version: 'v1.4.0' }, { agent_version: 'v0.9.0' });
    expect(versionBadge(updater, null)).toEqual({ text: 'relay v1.4.0', tone: 'neutral', detail: 'relay v1.4.0 · updater v0.9.0', label: 'relay version v1.4.0' });
  });

  it('keeps an unknown update state neutral and names no state for it', () => {
    expect(versionBadge(node({ state: 'rebooting' }), [])).toEqual({ text: 'v1.2.0', tone: 'neutral', detail: 'v1.2.0', label: 'version v1.2.0' });
  });

  it('lists every version issue, worst first, before the reported update problem', () => {
    const b = versionBadge(node({ state: 'error', last_error: 'download_failed' }), [
      verIssue('warn', 'NAS uses deprecated protocol v1, current is v2', 'nas-01', VERSION_KEY.protocolDeprecated),
      verIssue('critical', 'NAS is on v1.2.0, security update v1.4.0 required'),
    ]);
    expect(b).toMatchObject({ tone: 'crit', label: 'version v1.2.0, outdated (critical); protocol deprecated; update failed (download_failed)' });
    expect(b!.detail).toBe('v1.2.0 · NAS is on v1.2.0, security update v1.4.0 required · NAS uses deprecated protocol v1, current is v2 · update failed (download_failed)');
  });
});

describe('device row version badge', () => {
  beforeEach(resetSingletons);

  const card = (n: Node, openIssues: Issue[] = []) =>
    mount(DeviceRow, { props: { node: n, openIssues, now: Date.parse('2026-12-11T14:00:00Z') }, global: { plugins: [createAppRouter(createMemoryHistory())] } });
  const badgeOf = (n: Node, openIssues: Issue[] = []) => card(n, openIssues).find('[data-testid="ver-badge"]');
  const shown = (n: Node, openIssues: Issue[] = []) => {
    const b = badgeOf(n, openIssues);
    return { tone: b.attributes('data-tone'), text: b.find('.ver-t').text(), title: b.attributes('title'), label: b.find('.sr-only').text(), icon: b.find('svg').exists() };
  };

  it('is neutral and icon-free when up to date, next to the platform', () => {
    const w = card(node({}));
    expect(w.find('.dv-sub').text()).toMatch(/^Linux amd64 · /);
    expect(shown(node({}))).toEqual({ tone: 'neutral', text: 'v1.2.0', title: 'v1.2.0', label: 'version v1.2.0, up to date', icon: false });
  });

  it('warns from an open warn issue, with the issue title as detail', () => {
    expect(shown(node({ state: 'available', available_version: 'v1.4.0' }), [verIssue('warn', 'NAS is on v1.2.0, current is v1.4.0')])).toEqual({
      tone: 'warn', text: 'v1.2.0', title: 'v1.2.0 · NAS is on v1.2.0, current is v1.4.0', label: 'version v1.2.0, outdated', icon: true,
    });
  });

  it('is critical from an open critical issue', () => {
    expect(shown(node({}), [verIssue('critical', 'NAS uses protocol v1, this receiver needs v2 or later', 'nas-01', VERSION_KEY.protocolRefused)])).toMatchObject({
      tone: 'crit', title: 'v1.2.0 · NAS uses protocol v1, this receiver needs v2 or later', label: 'version v1.2.0, protocol refused (critical)', icon: true,
    });
  });

  it('is critical from the agent’s own security_forced report, before any issue', () => {
    expect(shown(node({ state: 'available', available_version: 'v1.4.0', security_forced: true }))).toEqual({
      tone: 'crit', text: 'v1.2.0', title: 'v1.2.0 · security update v1.4.0', label: 'version v1.2.0, security update required', icon: true,
    });
    // With the receiver's critical issue the title comes from the issue alone.
    expect(shown(node({ state: 'available', available_version: 'v1.4.0', security_forced: true }), [verIssue('critical', 'NAS is on v1.2.0, security update v1.4.0 required')]).title)
      .toBe('v1.2.0 · NAS is on v1.2.0, security update v1.4.0 required');
  });

  it.each([
    ['rolled_back', { rolled_back_from: 'v1.3.0' }, 'update rolled back from v1.3.0'],
    ['error', { last_error: 'feed_unreachable' }, 'update failed (feed_unreachable)'],
    ['blocked', {}, 'update blocked'],
  ] as const)('warns from update.state %s', (state, extra, note) => {
    expect(shown(node({ state, ...extra }))).toEqual({ tone: 'warn', text: 'v1.2.0', title: `v1.2.0 · ${note}`, label: `version v1.2.0, ${note}`, icon: true });
  });

  it('shows a host updater’s service and version, with the updater’s own version in the tooltip', () => {
    const updater = node({ component: 'relay', current_version: 'v1.4.0', mode: 'auto' }, { agent_version: 'v0.9.0' });
    expect(shown(updater)).toEqual({ tone: 'neutral', text: 'relay v1.4.0', title: 'relay v1.4.0 · updater v0.9.0', label: 'relay version v1.4.0, up to date', icon: false });
    const unknown = node({ component: 'cloud', state: 'error', last_error: 'compose_failed' }, { agent_version: 'v0.9.0' });
    expect(shown(unknown)).toMatchObject({ tone: 'warn', text: 'cloud', label: 'cloud version unknown, update failed (compose_failed)' });
  });

  it('shows a version without an update report, and is hidden for a node that never reported', () => {
    expect(shown(node(null))).toMatchObject({ tone: 'neutral', text: 'v1.2.0', label: 'version v1.2.0' });
    const never = card(mapNode(adrNeverSeenNode() as WireNode));
    expect(never.find('[data-testid="ver-badge"]').exists()).toBe(false);
    expect(never.find('.dv-sub').text()).toContain('No samples yet');
  });
});

describe('version badges in the app (fixture data)', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('shows a device’s badge next to its name and in the list', async () => {
    const { wrapper, router } = await mountApp('/game/devices');
    const rows = wrapper.findAll('.dv');
    expect(rows.map((c) => c.find('[data-testid="ver-badge"]').attributes('data-tone'))).toEqual(['neutral', 'warn']);
    await rows[0]!.trigger('click');
    await settle();
    const header = () => wrapper.find('h1 [data-testid="ver-badge"]');
    expect(wrapper.find('h1').text()).toContain('eu-1');
    expect(header().attributes('data-tone')).toBe('neutral');
    expect(header().attributes('title')).toBe('v0.3.1');
    expect(header().find('.sr-only').text()).toBe('version v0.3.1');

    await router.push('/game/devices');
    await settle();
    await wrapper.findAll('.dv')[1]!.trigger('click');
    await settle();
    expect(header().attributes('data-tone')).toBe('warn');
    expect(header().attributes('title')).toBe('v0.3.1 · update failed (download_timeout)');
    wrapper.unmount();
  });

  const homeBadges = (wrapper: Awaited<ReturnType<typeof mountApp>>['wrapper']) =>
    wrapper.findAll('.dv [data-testid="ver-badge"]').map((b) => [b.attributes('data-tone'), b.find('.ver-t').text(), b.find('.sr-only').text()]);

  it('demo home project shows up-to-date, failed and host-updater badges', async () => {
    const { wrapper } = await mountApp('/home/devices');
    expect(homeBadges(wrapper)).toEqual([
      ['neutral', 'v0.3.2', 'version v0.3.2, up to date'],
      ['warn', 'v0.3.1', 'version v0.3.1, update failed (feed_unreachable)'],
      ['neutral', 'v0.3.2', 'version v0.3.2'],
      ['neutral', 'relay v0.3.2', 'relay version v0.3.2, up to date'],
    ]);
    wrapper.unmount();
  });

  const unknown = [
    ['neutral', 'v0.3.2', 'version v0.3.2'],
    ['warn', 'v0.3.1', 'version v0.3.1, update failed (feed_unreachable)'],
    ['neutral', 'v0.3.2', 'version v0.3.2'],
    ['neutral', 'relay v0.3.2', 'relay version v0.3.2'],
  ];

  it('claims no issue state and no “up to date” while the open issues are loading', async () => {
    const ctx = createFixtureApi();
    vi.spyOn(ctx.client, 'listIssues').mockImplementation(() => new Promise(() => {}));
    const { wrapper } = await mountApp('/home/devices', ctx);
    expect(homeBadges(wrapper)).toEqual(unknown);
    await wrapper.find('.dv').trigger('click');
    await settle();
    expect(wrapper.find('h1 [data-testid="ver-badge"] .sr-only').text()).toBe('version v0.3.2');
    wrapper.unmount();
  });

  it('claims no issue state and no “up to date” when the open issues failed to load', async () => {
    const ctx = createFixtureApi();
    vi.spyOn(ctx.client, 'listIssues').mockRejectedValue(new Error('offline'));
    const { wrapper } = await mountApp('/home/devices', ctx);
    expect(homeBadges(wrapper)).toEqual(unknown);
    await wrapper.find('.dv').trigger('click');
    await settle();
    expect(wrapper.find('h1 [data-testid="ver-badge"] .sr-only').text()).toBe('version v0.3.2');
    wrapper.unmount();
  });
});
