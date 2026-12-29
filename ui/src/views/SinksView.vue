<script setup lang="ts">
/**
 * Sinks & Routing (approved mockup docs/mockups/zeroaggro-sinks.html): the routing card, one card
 * per cloud sink, and the add/edit drawer. Owners and editors change sinks; viewers, and everyone
 * while Cloud is unreachable, see them read-only. On a relay the page lists the sinks of its config
 * file with their delivery status, always read-only.
 */
import { computed, onBeforeUnmount, ref, watch } from 'vue';
import type { Project, Sink, SinkWithSecret } from '../api/types';
import Icon from '../components/Icon.vue';
import HomepagePreview from '../components/sinks/HomepagePreview.vue';
import SecretOnceDialog from '../components/sinks/SecretOnceDialog.vue';
import SinkCard from '../components/sinks/SinkCard.vue';
import SinkConfirmDialog from '../components/sinks/SinkConfirmDialog.vue';
import SinkDrawer from '../components/sinks/SinkDrawer.vue';
import QueryError from '../components/QueryError.vue';
import { useNow } from '../composables/live';
import { useApiContext } from '../composables/useApi';
import { useConnection } from '../composables/useConnection';
import { useCurrentProject } from '../composables/useCurrentProject';
import { useAccount, useMembers, useProjects, useSinks, useSinksByProject } from '../queries';
import { invalidateQueries } from '../queries/cache';
import { isShared } from '../domain/project';
import { describeSinkError, type DrawerStart, memberOptions } from '../domain/sinkForm';
import { foreignRoutes, minSeverityBadge, receivesEveryTag, routeRows, sinkDisplayName, sinkTypeInfo } from '../domain/sinks';

const ctx = useApiContext();
const { capabilities } = ctx;
const { projectId, project, open, health } = useCurrentProject();
const projects = useProjects();
const query = useSinks(projectId);
const sinks = computed<Sink[]>(() => query.value.data ?? []);
const now = useNow();
const { status } = useConnection();

/* ── Who may change sinks ── */

const viewer = computed(() => project.value?.role === 'viewer');
const offline = computed(() => status.value?.mode === 'cloud_offline');
const canEdit = computed(() => capabilities.sinks && !!project.value && !viewer.value && !offline.value);
const readOnlyReason = computed(() => {
  if (capabilities.relaySinks) return 'These sinks live in this relay’s config file. To add or change one, edit the file and restart the relay.';
  if (viewer.value) return `You’re a viewer in ${project.value?.name ?? 'this project'}. Owners and editors add, change, test and delete sinks.`;
  if (offline.value) return 'Cloud is unreachable. This is the last synced list; sinks can’t be changed until Cloud is back.';
  return null;
});
const readOnlyLabel = computed(() => (viewer.value ? 'Read-only · viewer' : 'Read-only'));

/* ── Members for email sinks: cloud lists them by address, the demo by name ── */

const membersQuery = useMembers(projectId);
const account = useAccount();
const members = computed(() => {
  if (capabilities.account) return memberOptions(membersQuery.value.data ?? [], account.value.data?.user.id ?? null);
  return memberOptions(project.value?.members ?? [], null);
});

/* ── Routing card ── */

const rows = computed(() => routeRows(sinks.value, open.value));
const everyTag = computed(() => sinks.value.filter(receivesEveryTag));
const unmatched = computed(() => sinks.value.filter((s) => s.relay?.fallback));
// Only shared projects can contribute isolation hints (see foreignRoutes), so only fetch theirs.
const otherIds = computed(() => (projects.value.data ?? []).filter((p) => p.id !== projectId.value && isShared(p)).map((p) => p.id));
const otherSinks = useSinksByProject(otherIds);
const foreign = computed(() => {
  if (!project.value || !otherSinks.value.data) return [];
  const others = (projects.value.data ?? [])
    .filter((p): p is Project => otherIds.value.includes(p.id))
    .map((p) => ({ project: p, sinks: otherSinks.value.data?.[p.id] ?? [] }));
  return foreignRoutes(project.value, sinks.value, others);
});
const onCount = computed(() => sinks.value.filter((s) => s.enabled).length);
const destLabel = (s: Sink) => {
  if (!s.enabled) return 'off';
  const b = minSeverityBadge(s.min_severity);
  return b ?? '';
};

/* ── Drawer and dialogs ── */

const drawer = ref<DrawerStart | null>(null);
const drawerKey = ref(0);
function openAdd() {
  if (!canEdit.value) return;
  drawer.value = { kind: 'add' };
  drawerKey.value++;
}
function openEdit(s: Sink) {
  drawer.value = { kind: 'edit', sink: s };
  drawerKey.value++;
}

const confirm = ref<{ kind: 'delete' | 'rotate'; sink: Sink } | null>(null);
const confirmBusy = ref(false);
const confirmError = ref<string | null>(null);
const once = ref<{ sinkName: string; secret: string } | null>(null);
const pageError = ref<string | null>(null);
const toggling = ref<string | null>(null);

const toast = ref<string | null>(null);
let toastTimer: ReturnType<typeof setTimeout> | undefined;
function showToast(msg: string) {
  toast.value = msg;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (toast.value = null), 2800);
}
onBeforeUnmount(() => clearTimeout(toastTimer));

/**
 * Where focus goes back to once the confirm and secret dialogs are gone (useModalFocus leaves that
 * to the caller): the control that opened the first of them, if it is still on the page. After a
 * delete that is Add sink, because the sink's own controls go with its card.
 */
let returnTo: HTMLElement | null = null;
const addButton = ref<HTMLElement | null>(null);
function rememberFocus() {
  if (!returnTo && document.activeElement instanceof HTMLElement) returnTo = document.activeElement;
}
watch(
  () => !confirm.value && !once.value,
  (clear) => {
    if (!clear) return;
    const el = returnTo;
    returnTo = null;
    if (el?.isConnected) el.focus();
    // The remembered control can be gone by now: keep focus inside the open drawer instead of
    // dropping it to <body>.
    if (el && document.activeElement !== el) document.querySelector<HTMLElement>('[data-testid="sink-drawer"]')?.focus();
  },
  { flush: 'post' },
);

// Another project's page must not keep this one's sink open: its PATCH would hit the new project.
watch(projectId, () => {
  drawer.value = null;
  confirm.value = null;
  once.value = null;
  returnTo = null;
});

function askConfirm(kind: 'delete' | 'rotate', sink: Sink) {
  rememberFocus();
  confirm.value = { kind, sink };
  confirmError.value = null;
}

async function runConfirm() {
  const c = confirm.value;
  if (!c || confirmBusy.value || !projectId.value) return;
  confirmBusy.value = true;
  confirmError.value = null;
  try {
    if (c.kind === 'delete') {
      await ctx.sinks.deleteSink(projectId.value, c.sink.id);
      // The drawer is modal, so a delete while it is open is of its own sink, even one just created.
      drawer.value = null;
      returnTo = addButton.value;
      showToast(`Deleted “${sinkDisplayName(c.sink)}”`);
    } else {
      const res = await ctx.sinks.rotateSecret(projectId.value, c.sink.id);
      if (res.secret) once.value = { sinkName: sinkDisplayName(res.sink), secret: res.secret };
    }
    confirm.value = null;
    invalidateQueries();
  } catch (err) {
    confirmError.value = describeSinkError(err, c.kind, Date.now()).text;
  } finally {
    confirmBusy.value = false;
  }
}

async function toggle(s: Sink) {
  if (!canEdit.value || toggling.value || !projectId.value) return;
  toggling.value = s.id;
  pageError.value = null;
  try {
    await ctx.sinks.updateSink(projectId.value, s.id, { enabled: !s.enabled });
    invalidateQueries();
  } catch (err) {
    pageError.value = describeSinkError(err, 'toggle', Date.now()).text;
  } finally {
    toggling.value = null;
  }
}

function onCreated(res: SinkWithSecret) {
  showToast(`Created “${sinkDisplayName(res.sink)}”`);
  if (res.secret) {
    rememberFocus();
    once.value = { sinkName: sinkDisplayName(res.sink), secret: res.secret };
  }
}
function onSaved(s: Sink) {
  showToast(`Saved “${sinkDisplayName(s)}”`);
  drawer.value = null;
}
</script>

<template>
  <div class="vh">
    <div class="vh-t">
      <h1>Sinks &amp; Routing</h1>
      <p>Sinks mirror the standing set: open posts, update edits in place where the target can, resolve removes or closes it.</p>
    </div>
    <div v-if="capabilities.sinks" class="vh-acts">
      <button
        ref="addButton"
        type="button"
        class="btn primary"
        :aria-disabled="!canEdit || undefined"
        :title="canEdit ? undefined : viewer ? 'Viewers can’t add sinks' : 'Needs Cloud'"
        data-testid="add-sink"
        @click="openAdd"
      >
        <Icon name="plus" />Add sink
      </button>
    </div>
  </div>

  <QueryError v-if="query.error" title="Couldn’t load sinks" :error="query.error" />
  <template v-else-if="query.data">
    <div v-if="readOnlyReason" class="note ro-note" data-testid="sinks-read-only"><Icon name="lock" /><span>{{ readOnlyReason }}</span></div>
    <div v-if="pageError" class="iwarn mb-3.5" role="alert"><Icon name="warn" /><span>{{ pageError }}</span></div>

    <section class="card">
      <div class="card-h"><Icon name="send" /><h3>Routing</h3><span class="dim">route tag → sinks in this project</span></div>
      <div class="card-b">
        <div class="routes" data-testid="routes">
          <div v-for="r in rows" :key="r.tag" class="route-row">
            <span><span class="tag">{{ r.tag }}</span></span><Icon name="arrow" />
            <span class="route-to">
              <span v-for="s in r.sinks" :key="s.id" class="dest" :class="{ off: !s.enabled }">
                <Icon :name="sinkTypeInfo(s.type).icon" /><span>{{ sinkDisplayName(s) }}</span><i v-if="destLabel(s)">· {{ destLabel(s) }}</i>
              </span>
              <span v-if="!r.sinks.length && !everyTag.length && !unmatched.length" class="dim">no sink — issues on this tag go nowhere</span>
            </span>
          </div>
          <div v-if="everyTag.length" class="route-row">
            <span><span class="tag untagged">every tag</span></span><Icon name="arrow" />
            <span class="route-to">
              <span v-for="s in everyTag" :key="s.id" class="dest" :class="{ off: !s.enabled }">
                <Icon :name="sinkTypeInfo(s.type).icon" /><span>{{ sinkDisplayName(s) }}</span><i v-if="destLabel(s)">· {{ destLabel(s) }}</i>
              </span>
              <span class="route-sub">A sink without route tags gets every issue of the project, tagged or not.</span>
            </span>
          </div>
          <div v-if="unmatched.length" class="route-row" data-testid="route-unmatched">
            <span><span class="tag untagged">unmatched</span></span><Icon name="arrow" />
            <span class="route-to">
              <span v-for="s in unmatched" :key="s.id" class="dest"><Icon :name="sinkTypeInfo(s.type).icon" /><span>{{ sinkDisplayName(s) }}</span></span>
              <span class="route-sub">The default Telegram chat gets every issue that no Telegram route matches.</span>
            </span>
          </div>
          <div v-for="f in foreign" :key="`${f.projectName}:${f.route}`" class="route-row off">
            <span><span class="tag">{{ f.route }}</span></span><Icon name="lock" />
            <span>No sink here — <span class="mono">{{ f.channel }}</span> lives in <b class="font-semibold">{{ f.projectName }}</b> and is isolated from this project.</span>
          </div>
          <p v-if="!rows.length && !everyTag.length && !unmatched.length && !foreign.length" class="dim text-[12.5px]">No route tags yet. Add a sink to start routing issues.</p>
        </div>
      </div>
    </section>

    <div class="sec-t"><h2>Sinks</h2><span>{{ sinks.length }} in {{ project?.name }} · {{ onCount }} on</span></div>
    <div v-if="sinks.length" class="sk-list">
      <SinkCard
        v-for="s in sinks"
        :key="s.id"
        :sink="s"
        :open="open"
        :can-edit="canEdit"
        :now="now"
        :toggling="toggling === s.id"
        @toggle="toggle(s)"
        @edit="openEdit(s)"
        @delete="askConfirm('delete', s)"
      />
    </div>
    <div v-else class="note" data-testid="sinks-empty">
      <Icon name="send" /><span>No sinks yet. Standing issues show in this dashboard only until you add one.</span>
    </div>
    <div v-if="!capabilities.relaySinks" class="note mt-3.5">
      <Icon name="lan" /><span><b>Sinks your relay delivers aren’t listed here.</b> They live in the relay’s config file, and Cloud stores nothing about them: no URL, no token.</span>
    </div>
  </template>
  <!-- Outside the list: it needs no sinks, so it stays when they cannot be loaded. -->
  <template v-if="capabilities.relaySinks">
    <div class="sec-t"><h2>Homepage</h2><span>what a customapi widget shows for the current standing set</span></div>
    <section class="card sink">
      <div class="sink-r"><HomepagePreview :open="open" :health="health" :project-name="project?.name ?? null" /></div>
    </section>
  </template>

  <SinkDrawer
    v-if="drawer && projectId && project"
    :key="drawerKey"
    :start="drawer"
    :project-id="projectId"
    :project-name="project.name"
    :sinks="sinks"
    :open="open"
    :can-edit="canEdit"
    :read-only-reason="readOnlyReason"
    :read-only-label="readOnlyLabel"
    :members="members"
    :sink-types="capabilities.sinkTypes"
    :relay-url="project.relay_url"
    :now="now"
    :paused="!!confirm || !!once"
    @close="drawer = null"
    @created="onCreated"
    @saved="onSaved"
    @delete="(s) => askConfirm('delete', s)"
    @rotate="(s) => askConfirm('rotate', s)"
  />
  <SinkConfirmDialog
    v-if="confirm"
    :kind="confirm.kind"
    :sink="confirm.sink"
    :sinks="sinks"
    :open="open"
    :busy="confirmBusy"
    :error="confirmError"
    @cancel="confirm = null"
    @confirm="runConfirm"
  />
  <SecretOnceDialog v-if="once" :sink-name="once.sinkName" :secret="once.secret" @done="once = null" />
  <div v-if="toast" class="toast" role="status" data-testid="sinks-toast"><Icon name="check" size="sm" />{{ toast }}</div>
</template>
