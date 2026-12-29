import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { createFixtureApi } from '../src/api/fixture';
import { issueTitles, mountApp, resetSingletons, settle } from './helpers';

describe('All Clear · Zero Aggro state', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('shows All Clear and the recently-resolved history when 0 issues are open', async () => {
    const ctx = createFixtureApi({ allClear: true });
    expect(await ctx.client.listIssues('home', 'open')).toEqual([]);
    const { wrapper } = await mountApp('/home/dashboard', ctx);

    const clear = wrapper.find('[data-testid="all-clear"]');
    expect(clear.exists()).toBe(true);
    expect(clear.find('h2').text().replace(/\s+/g, ' ')).toBe('All clear · Zero Aggro');
    expect(clear.text()).toContain('Personal · Home');
    // node_count is the total, so the stat must not claim the devices are online.
    expect(clear.find('[data-testid="all-clear-nodes"]').text()).toBe('4 devices');
    expect(wrapper.find('[data-testid="issue-list"]').exists()).toBe(false);

    // The board has cards, so the history stays out of their way; it lists the just-resolved issues first.
    const hist = wrapper.find('[data-testid="resolved-history"]');
    expect(hist.exists()).toBe(true);
    expect(hist.classes()).not.toContain('open');
    expect(clear.classes()).toContain('slim');
    await hist.find('.hist-head').trigger('click');
    const rows = hist.findAll('li');
    expect(rows.length).toBe(9); // 4 just resolved + 5 earlier
    expect(rows[0]!.text()).toContain('just now');

    // Nothing to count: the Dashboard has no badge, the inventory keeps its own.
    expect(wrapper.find('[data-testid="count-dashboard"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="count-devices"]').text()).toBe('4');
    wrapper.unmount();
  });

  it('expands the history by itself when there is nothing else to show; it can be collapsed', async () => {
    const ctx = createFixtureApi({ allClear: true });
    for (const c of (await ctx.board.getBoard('home')).cards) await ctx.board.deleteCard('home', c.id);
    const { wrapper } = await mountApp('/home/dashboard', ctx);
    expect(wrapper.find('[data-testid="all-clear"]').classes()).not.toContain('slim');
    expect(wrapper.find('[data-testid="resolved-history"]').classes()).toContain('open');
    const head = wrapper.find('[data-testid="resolved-history"] .hist-head');
    await head.trigger('click');
    expect(wrapper.find('[data-testid="resolved-history"]').classes()).not.toContain('open');
    expect(wrapper.findAll('[data-testid="resolved-history"] li')).toHaveLength(0);
    await head.trigger('click');
    expect(wrapper.findAll('[data-testid="resolved-history"] li').length).toBeGreaterThan(0);
    wrapper.unmount();
  });

  it('does not show All Clear while issues are open (history stays collapsed)', async () => {
    const { wrapper } = await mountApp('/home/dashboard');
    expect(wrapper.find('[data-testid="all-clear"]').exists()).toBe(false);
    expect(wrapper.text()).not.toContain('All clear');
    expect(issueTitles(wrapper)).toHaveLength(4);
    const hist = wrapper.find('[data-testid="resolved-history"]');
    expect(hist.exists()).toBe(true);
    expect(hist.classes()).not.toContain('open');
    expect(hist.find('.hist-head i').text()).toBe('5');
    wrapper.unmount();
  });

  it('the fixture-only demo switch flips between both states', async () => {
    const { wrapper } = await mountApp('/home/dashboard');
    await wrapper.find('button.demo').trigger('click');
    await settle();
    expect(wrapper.find('[data-testid="all-clear"]').exists()).toBe(true);
    await wrapper.find('button.demo').trigger('click');
    await settle();
    expect(wrapper.find('[data-testid="all-clear"]').exists()).toBe(false);
    expect(issueTitles(wrapper)).toHaveLength(4);
    wrapper.unmount();
  });
});
