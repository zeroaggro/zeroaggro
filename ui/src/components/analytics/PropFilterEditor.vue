<script setup lang="ts">
/**
 * Typed `prop = value` filters of one event: the active ones as chips and the form that adds one.
 * The Explorer and the Add stat drawer share it. Remount it (`:key`) for another event: an
 * unfinished filter means nothing there.
 */
import { computed, ref, useId, watch } from 'vue';
import type { AnalyticsPropKey } from '../../api/analyticsWire';
import { dominantKind, propKinds } from '../../domain/analytics';
import { MAX_PROP_FILTERS, parsePropFilter, propFilterValueText, samePropFilter, withPropFilter, type PropFilter, type PropFilterKind } from '../../domain/analyticsQuery';
import Icon from '../Icon.vue';

const props = withDefaults(
  defineProps<{
    filters: readonly PropFilter[];
    /** The prop keys the event carries. */
    keys: readonly AnalyticsPropKey[];
    /** The key a new filter starts on; else the most frequent one. */
    defaultKey?: string | null;
    /** Known values of the key being added (`key` event). */
    suggestions?: readonly string[];
    max?: number;
  }>(),
  { defaultKey: null, suggestions: () => [], max: MAX_PROP_FILTERS },
);
const emit = defineEmits<{
  'update:filters': [filters: PropFilter[]];
  /** The key being added; null while the form is closed. */
  key: [key: string | null];
}>();

const listId = useId();
const open = ref(false);
const error = ref<string | null>(null);
const key = ref('');
const kind = ref<PropFilterKind>('string');
const value = ref('');
const full = computed(() => props.filters.length >= props.max);
const kinds = computed<PropFilterKind[]>(() => {
  const k = props.keys.find((x) => x.key === key.value);
  return k ? propKinds(k) : ['string', 'number', 'bool'];
});

function openForm() {
  const k = props.keys.find((x) => x.key === props.defaultKey) ?? props.keys[0] ?? null;
  key.value = k?.key ?? '';
  kind.value = k ? dominantKind(k) : 'string';
  value.value = kind.value === 'bool' ? 'true' : '';
  error.value = null;
  open.value = true;
}
function close() {
  open.value = false;
  error.value = null;
}
watch([open, key], ([o, k]) => emit('key', o ? k : null));
watch(key, (k) => {
  const info = props.keys.find((x) => x.key === k);
  if (info) kind.value = dominantKind(info);
});
watch(kind, (k) => {
  if (k === 'bool' && value.value !== 'true' && value.value !== 'false') value.value = 'true';
  error.value = null;
});

/** Adds a filter, or replaces the one on its key; false (and the reason on screen) when it can't. */
function add(f: PropFilter): boolean {
  const next = withPropFilter(props.filters, f, props.max);
  if (!next.ok) {
    error.value = next.error;
    return false;
  }
  emit('update:filters', next.value);
  return true;
}
function submit() {
  const parsed = parsePropFilter(key.value, kind.value, value.value);
  if (!parsed.ok) error.value = parsed.error;
  else if (add(parsed.value)) close();
}
function remove(f: PropFilter) {
  error.value = null;
  emit(
    'update:filters',
    props.filters.filter((x) => !samePropFilter(x, f)),
  );
}
defineExpose({ add });
</script>

<template>
  <div class="pf">
    <div class="chips">
      <span v-for="f in filters" :key="f.key" class="fchip" data-testid="filter-chip">
        {{ f.key }} = {{ propFilterValueText(f) }}<em v-if="f.kind !== 'string'" class="dim"> ({{ f.kind }})</em>
        <button type="button" :aria-label="`Remove filter ${f.key} = ${propFilterValueText(f)}`" @click="remove(f)"><Icon name="x" /></button>
      </span>
      <button v-if="!open && !full && keys.length" type="button" class="btn sm" data-testid="filter-open" @click="openForm"><Icon name="plus" size="sm" />Add filter</button>
      <span v-if="full" class="hint">{{ filters.length }} of {{ max }} filters used.</span>
      <span v-else-if="!filters.length && !open" class="hint"><slot name="hint" /></span>
    </div>
    <form v-if="open && !full" class="addf" data-testid="filter-form" @submit.prevent="submit">
      <select v-model="key" class="in" aria-label="Property" data-testid="filter-key">
        <option v-for="k in keys" :key="k.key" :value="k.key">{{ k.key }}</option>
      </select>
      <select v-if="kinds.length > 1" v-model="kind" class="in" aria-label="Type" data-testid="filter-kind">
        <option v-for="k in kinds" :key="k" :value="k">{{ k }}</option>
      </select>
      <span>=</span>
      <select v-if="kind === 'bool'" v-model="value" class="in" aria-label="Value" data-testid="filter-value">
        <option value="true">true</option>
        <option value="false">false</option>
      </select>
      <input
        v-else
        v-model="value"
        class="in"
        :inputmode="kind === 'number' ? 'decimal' : 'text'"
        :placeholder="kind === 'number' ? 'number' : 'value'"
        :list="suggestions.length ? listId : undefined"
        aria-label="Value"
        data-testid="filter-value"
        style="width: 150px"
      />
      <datalist v-if="suggestions.length" :id="listId">
        <option v-for="v in suggestions" :key="v" :value="v" />
      </datalist>
      <button type="submit" class="btn sm primary" data-testid="filter-add">Add filter</button>
      <button type="button" class="btn sm ghost" @click="close">Cancel</button>
    </form>
    <p v-if="error" class="ferr" role="alert" data-testid="filter-error"><Icon name="crit" size="sm" />{{ error }}</p>
  </div>
</template>
