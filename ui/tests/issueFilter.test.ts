import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Issue, Source } from '../src/api/types';
import { EMPTY_FILTER, filterIssues, sourceTypeResolver } from '../src/domain/issues';
import { sortBySeverity, worstSeverity } from '../src/domain/severity';
import { useAppState } from '../src/state/appState';
import { issueTitles, mountApp, resetSingletons, settle } from './helpers';

function issue(id: string, severity: Issue['severity'], route: string, source_id: string): Issue {
  return {
    id, project_id: 'p', source_id, stable_key: id, severity, title: id, detail: '', url: '', route_tags: [route],
    status: 'open', first_seen_at: '2026-12-11T10:00:00Z', last_seen_at: '2026-12-11T10:00:00Z', resolved_at: null,
  };
}
const src = (id: string, type: Source['type']): Source => ({
  id, project_id: 'p', agent_id: null, type, name: id, description: null, runs_on: null, interval: 30,
  route_tags: [], enabled: true, receiver_owned: false, auto_claimed: null, created_at: null, local_only: false, loopback_allowlist: false,
});

describe('issue filtering helpers', () => {
  const issues = [
    issue('i1', 'info', 'ops', 'gh'),
    issue('w1', 'warn', 'ops', 'agent'),
    issue('c1', 'critical', 'home', 'ha'),
    issue('w2', 'warn', 'game', 'agent'),
    issue('i2', 'info', 'home', 'agent'),
  ];
  const typeOf = sourceTypeResolver([src('gh', 'github'), src('agent', 'agent'), src('ha', 'home_assistant')]);

  it('orders critical → warn → info and keeps input order within a severity', () => {
    expect(filterIssues(issues, EMPTY_FILTER, typeOf).map((i) => i.id)).toEqual(['c1', 'w1', 'w2', 'i1', 'i2']);
    expect(sortBySeverity(issues).map((i) => i.severity)).toEqual(['critical', 'warn', 'warn', 'info', 'info']);
  });

  it('filters by route tag', () => {
    expect(filterIssues(issues, { route: 'ops', source: null }, typeOf).map((i) => i.id)).toEqual(['w1', 'i1']);
    expect(filterIssues(issues, { route: 'home', source: null }, typeOf).map((i) => i.id)).toEqual(['c1', 'i2']);
  });

  it('filters by source kind, combined with the route', () => {
    expect(filterIssues(issues, { route: 'all', source: 'agent' }, typeOf).map((i) => i.id)).toEqual(['w1', 'w2', 'i2']);
    expect(filterIssues(issues, { route: 'home', source: 'agent' }, typeOf).map((i) => i.id)).toEqual(['i2']);
  });

  it('returns nothing for a filter with no match', () => {
    expect(filterIssues(issues, { route: 'nope', source: null }, typeOf)).toEqual([]);
    expect(filterIssues(issues, { route: 'all', source: 'imap' }, typeOf)).toEqual([]);
  });

  it('reports the worst severity, or ok when empty', () => {
    expect(worstSeverity(issues)).toBe('critical');
    expect(worstSeverity(issues.filter((i) => i.severity !== 'critical'))).toBe('warn');
    expect(worstSeverity([])).toBe('ok');
  });
});

describe('Standing issues list (overview, fixture data)', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    document.body.innerHTML = '';
    vi.restoreAllMocks();
  });

  it('renders open issues ordered critical → warn → info', async () => {
    const { wrapper } = await mountApp('/home/dashboard');
    expect(issueTitles(wrapper)).toEqual([
      'Freezer door open > 5m',
      'NAS /data at 84%',
      'IMAP Rule: DSGVO Request',
      'HomeWarden #4: bump vite',
    ]);
    const sevs = wrapper.findAll('[data-testid="issue"] .issue-row > .sev').map((n) => n.text());
    expect(sevs).toEqual(['critical', 'warn', 'warn', 'info']);
    wrapper.unmount();
  });

  it('filters by route tag and by source, and shows the empty-filter state', async () => {
    const { wrapper } = await mountApp('/home/dashboard');
    await wrapper.find('[data-testid="route-filter"] [data-route="home"]').trigger('click');
    expect(issueTitles(wrapper)).toEqual(['Freezer door open > 5m']);

    await wrapper.find('[data-testid="route-filter"] [data-route="all"]').trigger('click');
    await wrapper.find('[data-testid="source-filter"] [data-source="github"]').trigger('click');
    expect(issueTitles(wrapper)).toEqual(['HomeWarden #4: bump vite']);

    // Toggling the same source again clears it.
    await wrapper.find('[data-testid="source-filter"] [data-source="github"]').trigger('click');
    expect(issueTitles(wrapper)).toHaveLength(4);

    await wrapper.find('[data-testid="route-filter"] [data-route="game"]').trigger('click');
    expect(issueTitles(wrapper)).toEqual([]);
    const empty = wrapper.find('[data-testid="empty-filter"]');
    expect(empty.exists()).toBe(true);
    expect(empty.text()).toContain('No open issues match this filter');
    expect(empty.text()).toContain('game');
    wrapper.unmount();
  });

  it('resets filters when switching project', async () => {
    const { wrapper, router } = await mountApp('/home/dashboard');
    await wrapper.find('[data-testid="route-filter"] [data-route="home"]').trigger('click');
    await wrapper.find('[data-testid="source-filter"] [data-source="home_assistant"]').trigger('click');
    const { state } = useAppState();
    expect(state.filter).toEqual({ route: 'home', source: 'home_assistant' });

    await router.push('/game/dashboard');
    await settle();
    expect(state.projectId).toBe('game');
    expect(state.filter).toEqual({ route: 'all', source: null });
    expect(issueTitles(wrapper)).toEqual(['EU-1 Tickrate dipped to 42 TPS', 'Player spike: 94/100 slots']);
    expect(wrapper.find('[data-testid="route-filter"] [data-route="all"]').classes()).toContain('on');
    wrapper.unmount();
  });
});
