<script setup lang="ts">
/**
 * The Apps & Keys drawer with its rotate and delete dialogs, for the Apps list and an app's page:
 * `open()` it, or `open(true)` with the form for a new app. A key from a create or a rotation is
 * kept here, in full only until the drawer closes: never again after.
 */
import { ref } from 'vue';
import type { AnalyticsApp, AnalyticsAppWithKey } from '../../api/analyticsWire';
import type { Project } from '../../api/types';
import { useApiContext } from '../../composables/useApi';
import { changeOutcomeUnknown, describeAppError } from '../../domain/analytics';
import { dropApp } from '../../queries/analytics';
import { invalidateQueries } from '../../queries/cache';
import AppConfirmDialog from './AppConfirmDialog.vue';
import AppsKeysDrawer from './AppsKeysDrawer.vue';

const props = withDefaults(
  defineProps<{ project: Project; apps: readonly AnalyticsApp[]; currentId?: string | null; canEdit: boolean; /** The plan's daily event quota per app, when an overview told it. */ quota?: number | null }>(),
  { currentId: null, quota: null },
);
const emit = defineEmits<{ created: [app: AnalyticsApp]; deleted: [app: AnalyticsApp]; toast: [msg: string] }>();

const { analytics } = useApiContext();
const drawer = ref<{ create: boolean } | null>(null);
const drawerKey = ref(0);
const fresh = ref<Record<string, string>>({});
const confirm = ref<{ kind: 'rotate' | 'delete'; app: AnalyticsApp } | null>(null);
const busy = ref(false);
const error = ref<string | null>(null);

function open(create = false) {
  drawer.value = { create };
  drawerKey.value++;
}
function close() {
  drawer.value = null;
  fresh.value = {};
}
function onCreated(res: AnalyticsAppWithKey) {
  fresh.value = { ...fresh.value, [res.app.id]: res.key };
  emit('created', res.app);
  emit('toast', `${res.app.name} created · copy its key now`);
}
function ask(kind: 'rotate' | 'delete', app: AnalyticsApp) {
  if (!props.canEdit) return;
  error.value = null;
  confirm.value = { kind, app };
}
async function run() {
  const c = confirm.value;
  if (!c || busy.value) return;
  busy.value = true;
  error.value = null;
  try {
    if (c.kind === 'rotate') {
      const res = await analytics.rotateKey(props.project.id, c.app.id);
      fresh.value = { ...fresh.value, [res.app.id]: res.key };
      emit('toast', 'Key rotated · copy the new key now');
      invalidateQueries();
    } else {
      await analytics.deleteApp(props.project.id, c.app.id);
      const { [c.app.id]: _gone, ...rest } = fresh.value;
      fresh.value = rest;
      emit('deleted', c.app);
      dropApp(props.project.id, c.app.id);
    }
    confirm.value = null;
  } catch (err) {
    error.value = describeAppError(err, c.kind);
    if (changeOutcomeUnknown(err)) invalidateQueries();
  } finally {
    busy.value = false;
  }
}
defineExpose({ open });
</script>

<template>
  <AppsKeysDrawer
    v-if="drawer"
    :key="drawerKey"
    :project-id="project.id"
    :project-name="project.name"
    :apps="apps"
    :current-id="currentId"
    :can-edit="canEdit"
    :fresh="fresh"
    :quota="quota"
    :create="drawer.create"
    :paused="!!confirm"
    @close="close"
    @created="onCreated"
    @rotate="(a) => ask('rotate', a)"
    @delete="(a) => ask('delete', a)"
    @toast="(m) => emit('toast', m)"
  />
  <AppConfirmDialog v-if="confirm" :kind="confirm.kind" :app="confirm.app" :busy="busy" :error="error" @cancel="confirm = null" @confirm="run" />
</template>
