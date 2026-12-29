/**
 * The live preview of a stat that isn't saved yet. The cloud evaluates only saved stats, so this
 * reads the same events through the Explorer's queries: real numbers of the view's range, never
 * made-up ones. What only a saved stat has (all-time and daily totals) is not looked up: a scan of
 * a year of raw events per keystroke would be far too expensive. The card says so.
 */
import { onBeforeUnmount, ref, shallowRef, toValue, watch, type MaybeRefOrGetter, type Ref } from 'vue';
import type { AnalyticsClient, AnalyticsPropQuery, AnalyticsStatInput } from '../api/analytics';
import type { AnalyticsBoardEntry, AnalyticsNumericStats } from '../api/analyticsWire';
import { useApiContext } from '../composables/useApi';
import { DAY_MS, utcDayStart } from '../domain/analytics';
import { CARD_ROWS, fromStatFilters, statInputProblem } from '../domain/analyticsBoard';
import { parsePropFilter, withPropFilter, type AnalyticsQuery, type PropFilter, type TimeWindow } from '../domain/analyticsQuery';
import { encodedQuery } from './analytics';

export type StatResult = Omit<AnalyticsBoardEntry, 'stat'>;

/** Wait for the user to stop clicking through the form before asking. */
export const PREVIEW_DELAY_MS = 250;
const MINUTE = 60_000;
const RATE_MINUTES = 10;

/** The total of a numeric prop; an older cloud doesn't send `sum`. */
const sumOf = (n: AnalyticsNumericStats | null) => (n ? (n.sum ?? n.avg * n.count) : 0);

/** The values `input` has over `query` right now. */
export async function previewStat(analytics: AnalyticsClient, projectId: string, appId: string, input: AnalyticsStatInput, query: AnalyticsQuery, now: number): Promise<StatResult> {
  if (input.processor === 'live_sessions') return { live: (await analytics.boardLive(projectId, appId, query)).live };

  const filters = fromStatFilters(input.filters);
  const at = (props: readonly PropFilter[], window: TimeWindow = query.window): AnalyticsPropQuery => ({ ...query, window, name: input.event_name, props });
  const numeric = async (props: readonly PropFilter[], window?: TimeWindow) =>
    (await analytics.prop(projectId, appId, input.prop_key, at(props, window))).numeric;

  if (input.processor === 'stats') return { distribution: withSum(await numeric(filters)) };

  if (input.processor === 'breakdown') {
    const groups = await analytics.prop(projectId, appId, input.group_by, at(filters));
    const rows = groups.values.map((v) => ({ value: v.value, kind: v.kind, value_total: v.events, events: v.events }));
    if (!input.prop_key) {
      const total = rows.reduce((n, r) => n + r.events, 0) + groups.other_events;
      return { breakdown: { total, mode: 'count', rows, other_total: groups.other_events, other_events: groups.other_events } };
    }
    // Sums per value aren't one query: read them for the most frequent values, which is all a card lists.
    const top = rows.slice(0, CARD_ROWS);
    const [all, ...sums] = await Promise.all([
      numeric(filters),
      ...top.map((r) => {
        const group = parsePropFilter(input.group_by, r.kind, r.value);
        const narrowed = group.ok ? withPropFilter(filters, group.value) : group;
        return narrowed.ok ? numeric(narrowed.value) : Promise.resolve(null);
      }),
    ]);
    const summed = top.map((r, i) => ({ ...r, value_total: sumOf(sums[i] ?? null) })).sort((a, b) => b.value_total - a.value_total);
    const otherEvents = groups.other_events + rows.slice(CARD_ROWS).reduce((n, r) => n + r.events, 0);
    const listed = summed.reduce((n, r) => n + r.value_total, 0);
    // Events without the grouped prop are in no bar, so they only blur the total while there are others.
    const total = otherEvents ? sumOf(all ?? null) : listed;
    return {
      breakdown: {
        total,
        mode: 'sum',
        rows: summed,
        other_total: total - listed,
        other_events: otherEvents,
      },
    };
  }

  const total = async (window: TimeWindow): Promise<number> => {
    if (input.processor === 'sum') return sumOf(await numeric(filters, window));
    const { events } = await analytics.events(projectId, appId, at(filters, window));
    return events.find((e) => e.name === input.event_name)?.events ?? 0;
  };
  const day = utcDayStart(now);
  const minute = Math.ceil(now / MINUTE) * MINUTE;
  const [range, today, recent] = await Promise.all([
    total(query.window),
    total({ from: day, to: day + DAY_MS }),
    total({ from: minute - RATE_MINUTES * MINUTE, to: minute }),
  ]);
  return { counter: { today, rate_per_min: recent / RATE_MINUTES, this_year: range, all_time: range, range_total: range, daily_7d: [] } };
}

function withSum(n: AnalyticsNumericStats | null) {
  return n && { count: n.count, sum: sumOf(n), min: n.min, max: n.max, avg: n.avg, p50: n.p50, p90: n.p90 };
}

/** Previews `input` whenever its source changes; null input (a saved stat is edited) asks nothing. */
export function useStatPreview(
  projectId: MaybeRefOrGetter<string>,
  appId: MaybeRefOrGetter<string>,
  input: MaybeRefOrGetter<AnalyticsStatInput | null>,
  query: MaybeRefOrGetter<AnalyticsQuery>,
): { result: Readonly<Ref<StatResult>>; loading: Readonly<Ref<boolean>>; failed: Readonly<Ref<boolean>> } {
  const { analytics, now } = useApiContext();
  const result = shallowRef<StatResult>({});
  const loading = ref(false);
  const failed = ref(false);
  let run = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;

  // Title, unit, format and hero only change how the card shows the same values.
  const source = () => {
    const i = toValue(input);
    const qs = encodedQuery(toValue(query));
    if (!i || qs === null || statInputProblem({ ...i, title: 'preview', unit: '' })) return null;
    return JSON.stringify([toValue(projectId), toValue(appId), qs, i.processor, i.event_name, i.prop_key, i.group_by, i.filters]);
  };
  watch(
    [source, () => toValue(input)?.processor],
    ([key, processor], before) => {
      const n = ++run;
      clearTimeout(timer);
      failed.value = false;
      loading.value = key !== null;
      if (key === null || processor !== before[1]) result.value = {};
      if (key === null) return;
      timer = setTimeout(() => {
        previewStat(analytics, toValue(projectId), toValue(appId), toValue(input)!, toValue(query), now()).then(
          (r) => {
            if (n !== run) return;
            result.value = r;
            loading.value = false;
          },
          () => {
            if (n !== run) return;
            result.value = {};
            failed.value = true;
            loading.value = false;
          },
        );
      }, PREVIEW_DELAY_MS);
    },
    { immediate: true },
  );
  onBeforeUnmount(() => {
    run++;
    clearTimeout(timer);
  });
  return { result, loading, failed };
}
