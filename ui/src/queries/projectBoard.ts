/**
 * The project board (#278): its cards, the values of each card, the live preview of a draft, and
 * every change. Only for the cloud and the demo's cloud mode: callers pass null on a relay, which
 * has no `/board` routes.
 *
 * The board itself is a small read and lives in the shared cache with everything else. The values
 * of up to 24 cards don't: each card loads its own and refreshes on the board's one timer.
 */
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, toValue, watch, type ComputedRef, type MaybeRefOrGetter, type Ref } from 'vue';
import type { BoardCardInput, BoardCardPatch, BoardPreviewInput } from '../api/board';
import type { BoardCard, BoardCardData, BoardResponse } from '../api/boardWire';
import { ApiError, changeOutcomeUnknown } from '../api/errors';
import { isVisible, visibleInterval } from '../composables/live';
import { useApiContext } from '../composables/useApi';
import { movedIds } from '../domain/analyticsBoard';
import type { TimeWindow } from '../domain/analyticsQuery';
import { applyAndInvalidate, invalidateQueries, useQuery, type QueryResult } from './cache';

type Id = MaybeRefOrGetter<string | null | undefined>;

/** Refresh period of the cards' values. */
export const CARD_REFRESH_MS = 60_000;
/** Wait for the user to stop clicking through the form before asking. */
export const PREVIEW_DELAY_MS = 250;

const boardKey = (projectId: string) => `board:${projectId}`;
const change = (projectId: string, to: (cards: BoardCard[]) => BoardCard[]) =>
  applyAndInvalidate<BoardResponse>(boardKey(projectId), (b) => ({ ...b, cards: to(b.cards) }));

export interface ProjectBoardHandle {
  query: ComputedRef<QueryResult<BoardResponse>>;
  /** The cards in the order on screen, which a move changes at once. */
  cards: ComputedRef<BoardCard[]>;
  /** The changes below show at once when they succeed, and reject with the ApiError otherwise. */
  create(input: BoardCardInput): Promise<BoardCard>;
  update(cardId: string, patch: BoardCardPatch): Promise<BoardCard>;
  remove(cardId: string): Promise<void>;
  /** Moves the card right away; an order the server refused is replaced by the saved one. */
  move(cardId: string, dir: -1 | 1): Promise<void>;
}

export function useProjectBoard(projectId: Id): ProjectBoardHandle {
  const { board } = useApiContext();
  const query = useQuery(() => {
    const id = toValue(projectId);
    return id ? { key: boardKey(id), fetch: () => board.getBoard(id) } : null;
  });

  /** The order the user made that the server hasn't confirmed yet. */
  const order = shallowRef<{ projectId: string; ids: readonly string[] } | null>(null);
  const cards = computed<BoardCard[]>(() => {
    const list = query.value.data?.cards ?? [];
    const ids = order.value && order.value.projectId === toValue(projectId) ? order.value.ids : null;
    if (!ids) return list;
    const at = new Map(ids.map((id, i) => [id, i]));
    return [...list].sort((a, b) => (at.get(a.id) ?? ids.length) - (at.get(b.id) ?? ids.length));
  });

  function need(): string {
    const id = toValue(projectId);
    if (!id) throw new Error('project board: no project');
    return id;
  }
  /** Runs a request; after a failure that means the board here is outdated, or may be, reloads it. */
  async function send<T>(run: () => Promise<T>): Promise<T> {
    try {
      return await run();
    } catch (err) {
      if ((err instanceof ApiError && ['not_found', 'conflict'].includes(err.code)) || changeOutcomeUnknown(err)) invalidateQueries();
      throw err;
    }
  }

  async function create(input: BoardCardInput): Promise<BoardCard> {
    const id = need();
    const card = await send(() => board.createCard(id, input));
    change(id, (list) => [...list.slice(0, card.position), card, ...list.slice(card.position)]);
    return card;
  }
  async function update(cardId: string, patch: BoardCardPatch): Promise<BoardCard> {
    const id = need();
    const card = await send(() => board.updateCard(id, cardId, patch));
    change(id, (list) => list.map((c) => (c.id === cardId ? card : c)));
    return card;
  }
  async function remove(cardId: string): Promise<void> {
    const id = need();
    await send(() => board.deleteCard(id, cardId));
    change(id, (list) => list.filter((c) => c.id !== cardId));
  }

  // Quick moves in a row send one order at a time, and the last one always goes out.
  let saving: Promise<void> | null = null;
  function move(cardId: string, dir: -1 | 1): Promise<void> {
    const id = need();
    order.value = { projectId: id, ids: movedIds(cards.value.map((c) => c.id), cardId, dir) };
    saving ??= saveOrder().finally(() => (saving = null));
    return saving;
  }
  async function saveOrder(): Promise<void> {
    while (order.value) {
      const sent = order.value;
      try {
        const saved = await board.reorderCards(sent.projectId, sent.ids);
        // A move made meanwhile is newer than this answer; it is sent next.
        if (order.value !== sent) continue;
        change(sent.projectId, () => saved);
        order.value = null;
      } catch (err) {
        order.value = null;
        invalidateQueries();
        throw err;
      }
    }
  }

  return { query, cards, create, update, remove, move };
}

/** Counts up whenever the cards should refresh: every minute on screen and on coming back. Never in the demo. */
export function useBoardTick(): Readonly<Ref<number>> {
  const { mode } = useApiContext();
  const tick = ref(0);
  if (mode === 'http') {
    const bump = () => {
      tick.value++;
    };
    const interval = visibleInterval(bump, CARD_REFRESH_MS);
    const onVisibility = () => {
      if (isVisible()) bump();
      interval.restart();
    };
    onMounted(() => {
      document.addEventListener('visibilitychange', onVisibility);
      interval.restart();
    });
    onBeforeUnmount(() => {
      interval.stop();
      document.removeEventListener('visibilitychange', onVisibility);
    });
  }
  return tick;
}

export interface LoadedData {
  data: Readonly<Ref<BoardCardData | null>>;
  /** Why the latest request failed; `data` keeps the last good values of the same card. */
  error: Readonly<Ref<unknown>>;
  /** The user waits for this: not set by a refresh on time. */
  loading: Readonly<Ref<boolean>>;
}

/**
 * The values of one card. A chart names the window it shows (`show`); the other kinds load the
 * card's own. Only the latest request counts: an answer that was overtaken by a zoom, an edit or
 * another card is dropped.
 */
export function useCardData(
  projectId: MaybeRefOrGetter<string>,
  card: MaybeRefOrGetter<BoardCard>,
  tick: MaybeRefOrGetter<number>,
): LoadedData & { show: (w: TimeWindow) => void; retry: () => void } {
  const { board } = useApiContext();
  const data = shallowRef<BoardCardData | null>(null);
  const error = shallowRef<unknown>(null);
  const loading = ref(false);
  let window: TimeWindow | null = null;
  let run = 0;
  let running = false;

  async function load(background = false): Promise<void> {
    const c = toValue(card);
    if (c.kind === 'fleet_health' || (c.kind === 'chart' && !window)) return;
    const n = ++run;
    running = true;
    if (!background) loading.value = true;
    try {
      const answer = await board.getCardData(toValue(projectId), c.id, c.kind === 'chart' && window ? { from: window.from, to: window.to } : undefined);
      if (n !== run) return;
      data.value = answer;
      error.value = null;
    } catch (err) {
      if (n === run) error.value = err;
    } finally {
      if (n === run) {
        running = false;
        loading.value = false;
      }
    }
  }

  /** What the values depend on; a new title or place on the board doesn't reload them. */
  const config = () => {
    const c = toValue(card);
    return JSON.stringify([toValue(projectId), c.id, c.kind, c.window, c.series]);
  };
  watch(config, () => {
    // Old values don't answer the new card, and their series may not exist in it.
    data.value = null;
    error.value = null;
    run++;
    void load();
  });
  watch(
    () => toValue(tick),
    () => {
      // Never stack on a slow answer; requests time out, so a hung one can't stop this for good.
      if (!running) void load(true);
    },
  );
  // A chart has asked for its window by now.
  onMounted(() => {
    if (toValue(card).kind !== 'chart') void load();
  });
  onBeforeUnmount(() => run++);

  return {
    data,
    error,
    loading,
    show(w) {
      window = w;
      void load();
    },
    retry: () => void load(),
  };
}

/** The values of a card that isn't saved, asked for once the form settles. Null input asks nothing. */
export function useCardPreview(projectId: MaybeRefOrGetter<string>, input: MaybeRefOrGetter<BoardPreviewInput | null>): LoadedData & { retry: () => void } {
  const { board } = useApiContext();
  const data = shallowRef<BoardCardData | null>(null);
  const error = shallowRef<unknown>(null);
  const loading = ref(false);
  let run = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;

  async function load(n: number): Promise<void> {
    try {
      const answer = await board.preview(toValue(projectId), toValue(input)!);
      if (n === run) data.value = answer;
    } catch (err) {
      if (n !== run) return;
      data.value = null;
      error.value = err;
    } finally {
      if (n === run) loading.value = false;
    }
  }
  function ask(delay: number) {
    const n = ++run;
    clearTimeout(timer);
    error.value = null;
    loading.value = toValue(input) !== null;
    if (loading.value) timer = setTimeout(() => void load(n), delay);
    else data.value = null;
  }
  watch(
    () => {
      const i = toValue(input);
      return i && JSON.stringify([toValue(projectId), i]);
    },
    () => ask(PREVIEW_DELAY_MS),
    { immediate: true },
  );
  // Another kind doesn't draw these values; another series, metric or window replaces them when it is there.
  watch(
    () => toValue(input)?.kind,
    () => (data.value = null),
  );
  onBeforeUnmount(() => {
    run++;
    clearTimeout(timer);
  });
  return { data, error, loading, retry: () => ask(0) };
}
