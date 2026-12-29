import { flushPromises } from '@vue/test-utils';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { effectScope, nextTick, ref } from 'vue';
import { resetQueryCache, useQuery } from '../src/queries/cache';

describe('query cache: transient windows', () => {
  beforeEach(resetQueryCache);

  /** A chart that moves through windows 0..n-1. */
  async function zoomThrough(n: number, transient: boolean) {
    const fetch = vi.fn(async (i: number) => i);
    const at = ref(0);
    const scope = effectScope();
    const result = scope.run(() => useQuery(() => ({ key: `w:${at.value}`, transient, fetch: () => fetch(at.value) })))!;
    const go = async (i: number) => {
      at.value = i;
      await nextTick();
      await flushPromises();
    };
    for (let i = 0; i < n; i++) await go(i);
    return { fetch, go, result, scope };
  }

  it('keeps the latest windows for a way back and drops the older ones', async () => {
    const { fetch, go, result, scope } = await zoomThrough(50, true);
    expect(fetch).toHaveBeenCalledTimes(50);
    await go(45);
    expect(result.value.data).toBe(45);
    expect(fetch).toHaveBeenCalledTimes(50);
    await go(3);
    expect(result.value.data).toBe(3);
    expect(fetch).toHaveBeenCalledTimes(51);
    scope.stop();
  });

  it('never drops a window that is still shown', async () => {
    const other = effectScope();
    const shown = other.run(() => useQuery(() => ({ key: 'w:0', transient: true, fetch: async () => 0 })))!;
    const { scope } = await zoomThrough(80, true);
    expect(shown.value.data).toBe(0);
    scope.stop();
    other.stop();
  });

  it('keeps everything else', async () => {
    const { fetch, go, scope } = await zoomThrough(50, false);
    await go(0);
    expect(fetch).toHaveBeenCalledTimes(50);
    scope.stop();
  });
});
