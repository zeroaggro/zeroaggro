<script setup lang="ts">
/**
 * Apps (approved mockup docs/mockups/zeroaggro-project-workspace.html, issue #278): the project's
 * games and tools. A card opens the app; adding one shows its write key and the SDK snippet in the
 * Apps & Keys drawer. Cloud only: App.vue never mounts it without `capabilities.analytics`.
 */
import { computed, onMounted, ref } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import AppCard from '../components/analytics/AppCard.vue';
import AppManager from '../components/analytics/AppManager.vue';
import NoticeToast from '../components/analytics/NoticeToast.vue';
import Icon from '../components/Icon.vue';
import QueryError from '../components/QueryError.vue';
import { useNow } from '../composables/live';
import { useAppInventory } from '../composables/useAppInventory';
import { useNotice } from '../composables/useNotice';
import { plural } from '../domain/project';
import { planName } from '../domain/projects';
import { useProjectDetails } from '../queries';
import { SETUP_QUERY } from '../router/views';

const now = useNow();
const { projectId, project, relayDemo, canEdit, appsQ, apps, add, remove } = useAppInventory();
const { notice, notify, runNotice } = useNotice();
const details = useProjectDetails(projectId);
const planLine = computed(() => {
  if (!appsQ.value.data) return null;
  const d = details.value.data;
  const n = apps.value.length;
  return d ? `${n} of ${plural(d.limits.max_analytics_apps, 'app', 'apps')} on ${planName(d.project.plan_tier)}` : plural(n, 'app', 'apps');
});
const manager = ref<InstanceType<typeof AppManager> | null>(null);

// "Add app" on an empty project's Dashboard opens the form right away.
const route = useRoute();
const router = useRouter();
onMounted(() => {
  if (route.query[SETUP_QUERY] === undefined) return;
  if (canEdit.value) manager.value?.open(true);
  void router.replace({ query: {} });
});
</script>

<template>
  <div class="an ws">
    <div class="vh">
      <div class="vh-t">
        <h1>Apps</h1>
        <p>Anonymous usage stats for the games and tools of this project.<template v-if="planLine && !relayDemo">{{ ' ' }}<span data-testid="app-count">{{ planLine }}</span>.</template></p>
      </div>
      <div v-if="canEdit && !relayDemo && apps.length" class="vh-acts">
        <button type="button" class="btn" data-testid="open-keys" @click="manager?.open()"><Icon name="key" />Apps &amp; Keys</button>
        <button type="button" class="btn primary" data-testid="add-app" @click="manager?.open(true)"><Icon name="plus" />Add app</button>
      </div>
    </div>

    <div v-if="relayDemo" class="note" data-testid="an-relay">
      <Icon name="cloud" />
      <div><b>Apps live in ZeroAggro Cloud.</b> The Local Relay collects no analytics and has no copy of it, so this view is hidden in LAN Mode.</div>
    </div>
    <QueryError v-else-if="appsQ.error && !appsQ.data" title="Couldn’t load the apps" :error="appsQ.error" />
    <p v-else-if="!appsQ.data" class="dim" role="status">Loading…</p>
    <div v-else-if="!apps.length" class="empty" data-testid="empty-apps">
      <div class="empty-ic"><Icon name="gamepad" /></div>
      <h2>No apps yet</h2>
      <p>Add a game or tool to get a write key and an SDK snippet. Sessions, session length, levels and your own events show up here.</p>
      <button v-if="canEdit" type="button" class="btn primary" data-testid="add-app" @click="manager?.open(true)"><Icon name="plus" />Add app</button>
      <p v-else class="hint">You’re a viewer in this project. Ask an owner or editor to add an app.</p>
    </div>
    <div v-else-if="projectId" class="apps" data-testid="app-grid">
      <AppCard v-for="a in apps" :key="a.id" :project-id="projectId" :app="a" :now="now" />
    </div>

    <AppManager v-if="project" ref="manager" :project="project" :apps="apps" :can-edit="canEdit" @created="add" @deleted="(a) => (remove(a.id), notify(`${a.name} deleted`))" @toast="notify" />
    <NoticeToast v-if="notice" :notice="notice" @action="runNotice" />
  </div>
</template>
