<script setup lang="ts">
/**
 * The controls of an app's page: the switch to another app and, once the app has data, the range
 * and the version / OS filters (one value each, like the approved mockup).
 */
import { nextTick, onBeforeUnmount, ref, watch } from 'vue';
import type { AnalyticsApp } from '../../api/analyticsWire';
import { appInitials, versionLabel } from '../../domain/analytics';
import { ANALYTICS_RANGES, OS_FAMILIES, type AnalyticsRange, type OsFamily } from '../../domain/analyticsQuery';
import Icon from '../Icon.vue';
import SegButton from '../SegButton.vue';

const props = defineProps<{
  apps: readonly AnalyticsApp[];
  app: AnalyticsApp;
  /** Show the range and the filters (an app with data). */
  filters: boolean;
  range: AnalyticsRange;
  version: string | null;
  os: OsFamily | null;
  /** Versions to offer: the overview's facet plus the current pick. */
  versions: readonly string[];
}>();
const emit = defineEmits<{ app: [id: string]; keys: []; range: [r: AnalyticsRange]; version: [v: string | null]; os: [v: OsFamily | null] }>();

const ALL = '\u0000all';
const btn = ref<HTMLButtonElement | null>(null);
const menu = ref<HTMLElement | null>(null);
const open = ref(false);
const pos = ref({ left: 0, top: 0 });

function toggle() {
  if (open.value) return close();
  const r = btn.value?.getBoundingClientRect();
  pos.value = { left: Math.max(12, r?.left ?? 0), top: (r?.bottom ?? 0) + 6 };
  open.value = true;
  void nextTick(() => menu.value?.querySelector<HTMLElement>('[aria-checked="true"], .menu-i')?.focus());
}
function close(refocus = false) {
  open.value = false;
  if (refocus) btn.value?.focus();
}
function pick(id: string) {
  close(true);
  if (id !== props.app.id) emit('app', id);
}
function onDocPointer(e: PointerEvent) {
  const t = e.target as Node | null;
  if (t && !menu.value?.contains(t) && !btn.value?.contains(t)) close();
}
function onKey(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault();
    close(true);
  }
}
watch(open, (o) => {
  if (o) {
    document.addEventListener('pointerdown', onDocPointer, true);
    window.addEventListener('keydown', onKey, true);
  } else {
    document.removeEventListener('pointerdown', onDocPointer, true);
    window.removeEventListener('keydown', onKey, true);
  }
});
onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', onDocPointer, true);
  window.removeEventListener('keydown', onKey, true);
});

function onVersion(e: Event) {
  const v = (e.target as HTMLSelectElement).value;
  emit('version', v === ALL ? null : v);
}
function onOs(e: Event) {
  const v = (e.target as HTMLSelectElement).value;
  emit('os', v === ALL ? null : (OS_FAMILIES.find((o) => o === v) ?? null));
}
</script>

<template>
  <div class="an-head" data-testid="an-head">
    <button
      ref="btn"
      type="button"
      class="app-btn"
      aria-haspopup="menu"
      :aria-expanded="open"
      title="Switch app"
      data-testid="app-switch"
      @click="toggle"
    >
      <span class="app-av">{{ appInitials(app.name) }}</span><b>{{ app.name }}</b><Icon name="down" size="sm" />
    </button>
    <span class="spacer" />
    <template v-if="filters">
      <div class="seg" role="group" aria-label="Date range">
        <SegButton v-for="r in ANALYTICS_RANGES" :key="r" :on="range === r" :data-testid="`range-${r}`" @click="emit('range', r)">{{ r }}</SegButton>
      </div>
      <label class="flt" :class="{ set: version !== null }">
        <span>Version</span>
        <select aria-label="Version" data-testid="flt-version" :value="version ?? ALL" @change="onVersion">
          <option :value="ALL">All</option>
          <option v-for="v in versions" :key="v" :value="v">{{ versionLabel(v) }}</option>
        </select>
      </label>
      <label class="flt" :class="{ set: os !== null }">
        <span>OS</span>
        <select aria-label="OS" data-testid="flt-os" :value="os ?? ALL" @change="onOs">
          <option :value="ALL">All</option>
          <option v-for="o in OS_FAMILIES" :key="o" :value="o">{{ o }}</option>
        </select>
      </label>
    </template>

    <Teleport to="body">
      <div v-if="open" ref="menu" class="menu an-menu" role="menu" aria-label="Apps" :style="{ left: `${pos.left}px`, top: `${pos.top}px` }" data-testid="app-menu">
        <div class="menu-h">Apps</div>
        <button
          v-for="a in apps"
          :key="a.id"
          type="button"
          class="menu-i"
          role="menuitemradio"
          :aria-checked="a.id === app.id"
          :data-testid="`app-item-${a.id}`"
          @click="pick(a.id)"
        >
          <span class="app-av">{{ appInitials(a.name) }}</span>
          <span class="app-mi">
            <b>{{ a.name }}</b>
            <span class="menu-sub">{{ a.disabled ? 'Disabled' : 'Accepting events' }}</span>
          </span>
          <Icon v-if="a.id === app.id" name="check" class="check" />
        </button>
        <button type="button" class="menu-i" role="menuitem" data-testid="app-menu-keys" @click="(close(), emit('keys'))"><Icon name="key" />Apps &amp; Keys…</button>
      </div>
    </Teleport>
  </div>
</template>
