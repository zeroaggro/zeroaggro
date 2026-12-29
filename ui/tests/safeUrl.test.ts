import { mount } from '@vue/test-utils';
import { describe, expect, it } from 'vitest';
import type { Issue } from '../src/api/types';
import IssueRow from '../src/components/overview/IssueRow.vue';
import { connectionDisplay } from '../src/domain/connection';
import { hostOf, safeHttpUrl } from '../src/domain/format';

describe('safeHttpUrl', () => {
  it('allows only absolute http: and https: URLs', () => {
    expect(safeHttpUrl('http://192.168.1.50:8080')).toBe('http://192.168.1.50:8080');
    expect(safeHttpUrl('https://github.example/HomeWarden/pull/4')).toBe('https://github.example/HomeWarden/pull/4');
    expect(safeHttpUrl('javascript:alert(1)')).toBeNull();
    expect(safeHttpUrl(' JavaScript:alert(1)')).toBeNull();
    expect(safeHttpUrl('data:text/html,<script>alert(1)</script>')).toBeNull();
    expect(safeHttpUrl('/relative/path')).toBeNull();
    expect(safeHttpUrl('//cdn.example/x')).toBeNull();
    expect(safeHttpUrl('')).toBeNull(); // protocol: "" means unset
    expect(safeHttpUrl(null)).toBeNull();
    expect(safeHttpUrl(undefined)).toBeNull();
  });

  it('hostOf only names hosts of safe URLs', () => {
    expect(hostOf('http://192.168.1.50:8080')).toBe('192.168.1.50');
    expect(hostOf('javascript:alert(1)')).toBe('');
    expect(hostOf('not a url')).toBe('');
  });

  it('hides the relay switch when relay_url is not http(s)', () => {
    const d = connectionDisplay({ mode: 'cloud_offline', region: null, relay_url: 'javascript:alert(1)', cached_at: null });
    expect(d.relayHost).toBe('');
    expect(d.sub).toBe('Reconnecting…');
  });
});

describe('IssueRow link', () => {
  const issue = (url: string, detail = 'D'): Issue => ({
    id: 'i1', project_id: 'p', source_id: 's', stable_key: 'k', severity: 'warn', title: 'T', detail, url,
    route_tags: [], status: 'open', first_seen_at: '2026-12-11T19:00:00Z', last_seen_at: '2026-12-11T19:00:00Z', resolved_at: null,
  });
  const render = (url: string, detail?: string) =>
    mount(IssueRow, { props: { issue: issue(url, detail), source: null, now: Date.parse('2026-12-11T20:00:00Z'), expanded: true } });

  it('renders an http(s) link and drops a javascript: one', () => {
    expect(render('https://github.example/x/pull/1').find('a').attributes('href')).toBe('https://github.example/x/pull/1');
    expect(render('javascript:alert(1)').find('a').exists()).toBe(false);
    expect(render('data:text/html,x').find('a').exists()).toBe(false);
    expect(render('').find('a').exists()).toBe(false);
  });

  it('hides an empty detail', () => {
    expect(render('', 'Some detail').find('.issue-detail').text()).toBe('Some detail');
    expect(render('', '').find('.issue-detail').exists()).toBe(false);
  });
});
