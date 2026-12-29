import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { VueWrapper } from '@vue/test-utils';
import { createFixtureApi } from '../src/api/fixture';
import { useAppState } from '../src/state/appState';
import { mountApp, resetSingletons, settle } from './helpers';

let mounted: VueWrapper | null = null;

describe('request fan-out', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    document.body.innerHTML = '';
  });

  it('loads the project menu counts only once the menu is first opened', async () => {
    const ctx = createFixtureApi();
    const listIssues = vi.spyOn(ctx.client, 'listIssues');
    const { wrapper } = await mountApp('/home/dashboard', ctx);
    mounted = wrapper;
    expect(listIssues.mock.calls.filter(([id]) => id === 'game')).toEqual([]);
    expect(wrapper.find('.menu').text()).not.toContain('open');

    useAppState().actions.openMenu(10, 10);
    await settle();
    expect(listIssues).toHaveBeenCalledWith('game', 'open');
    expect(wrapper.find('.menu').text()).toContain('2 open');
  });

  it('fetches other projects’ sinks only for shared projects', async () => {
    // From "game", the only other project ("home") is private: no request for its sinks.
    const ctx = createFixtureApi();
    const listSinks = vi.spyOn(ctx.client, 'listSinks');
    mounted = (await mountApp('/game/sinks', ctx)).wrapper;
    expect(listSinks.mock.calls.map(([id]) => id)).toEqual(['game']);
  });

  it('still fetches a shared other project’s sinks for isolation hints', async () => {
    const ctx = createFixtureApi();
    const listSinks = vi.spyOn(ctx.client, 'listSinks');
    mounted = (await mountApp('/home/sinks', ctx)).wrapper;
    expect(listSinks.mock.calls.map(([id]) => id).sort()).toEqual(['game', 'home']);
  });
});
