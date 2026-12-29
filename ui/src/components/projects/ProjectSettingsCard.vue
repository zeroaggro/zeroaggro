<script setup lang="ts">
/**
 * Project settings of Team & Settings (approved mockup docs/mockups/zeroaggro-projects.html, P2;
 * cloud only): the name, which owners change in place, and what the project uses of its plan.
 * Quotas come from the plan of the account that pays for the project; that account is never named
 * to the others. When the details can't be loaded the name still works.
 */
import { computed, onBeforeUnmount, ref, useId, watch } from 'vue';
import type { Project } from '../../api/types';
import { useApiContext } from '../../composables/useApi';
import { useCountdown } from '../../composables/useCountdown';
import { useProjectLifecycle } from '../../composables/useProjectLifecycle';
import { formatCount } from '../../domain/format';
import { waitParts } from '../../domain/password';
import {
  describeProjectError,
  planName,
  projectNameProblem,
  projectQuotas,
  quotaLimitNote,
  retentionParts,
  seatsLine,
  type ProjectFailure,
} from '../../domain/projects';
import { useMembers, useNodes, usePendingInvitations, useProjectDetails } from '../../queries';
import { useAnalyticsApps } from '../../queries/analytics';
import { invalidateQueries } from '../../queries/cache';
import Icon from '../Icon.vue';

const props = defineProps<{ project: Project }>();

const SAVED_MS = 2500;

const { projects, now, capabilities } = useApiContext();
const lifecycle = useProjectLifecycle();
const nameId = useId();
const helpId = useId();
const projectId = computed(() => props.project.id);
const isOwner = computed(() => props.project.role === 'owner');

/* ───────── Name ───────── */
const draft = ref(props.project.name);
const busy = ref(false);
const saved = ref(false);
const failure = ref<ProjectFailure | null>(null);
const { seconds: waitSec, start: startWait } = useCountdown(now);
const wait = computed(() => waitParts(waitSec.value));
let savedTimer: ReturnType<typeof setTimeout> | undefined;
onBeforeUnmount(() => clearTimeout(savedTimer));

// Someone else renamed it (or a refetch confirmed an unconfirmed save): follow, unless the user is editing.
watch(
  () => props.project.name,
  (name, before) => {
    if (draft.value === before) draft.value = name;
    if (failure.value && draft.value.trim() === name) failure.value = null;
  },
);
const changed = computed(() => draft.value.trim() !== props.project.name);
const problem = computed(() => (changed.value ? projectNameProblem(draft.value) : null));
const canSave = computed(() => changed.value && !problem.value && !busy.value && waitSec.value === 0);
const error = computed(() => (problem.value ? { lead: '', text: problem.value } : failure.value));
watch(draft, () => {
  if (changed.value) saved.value = false;
  if (waitSec.value === 0) failure.value = null;
});

async function save() {
  if (!canSave.value) return;
  busy.value = true;
  failure.value = null;
  try {
    const res = await projects.rename(projectId.value, draft.value.trim());
    draft.value = res.project.name;
    lifecycle.renamed(projectId.value, res.project.name);
    saved.value = true;
    clearTimeout(savedTimer);
    savedTimer = setTimeout(() => (saved.value = false), SAVED_MS);
  } catch (err) {
    const f = describeProjectError(err, 'rename', now());
    failure.value = f;
    startWait(f.retryAt);
    if (f.stale) invalidateQueries();
  } finally {
    busy.value = false;
  }
}

/* ───────── Plan and quotas ───────── */
const detailsQuery = useProjectDetails(projectId);
const nodes = useNodes(projectId);
const members = useMembers(projectId);
const invitations = usePendingInvitations(projectId, isOwner);
const apps = useAnalyticsApps(projectId);

const details = computed(() => detailsQuery.value.data ?? null);
const tier = computed(() => details.value?.project.plan_tier ?? '');
const memberCount = computed(() => members.value.data?.length ?? null);
/** Null for editors and viewers (the server tells only owners), and until they load. */
const pendingCount = computed(() => (isOwner.value ? (invitations.value.data?.length ?? null) : null));
const meters = computed(() => {
  if (!details.value) return [];
  const list = projectQuotas(details.value.limits, {
    agents: nodes.value.data?.length ?? null,
    // An owner's count waits for the invitations: they take seats too.
    members: memberCount.value === null || (isOwner.value && pendingCount.value === null) ? null : memberCount.value + (pendingCount.value ?? 0),
    apps: apps.value.data?.length ?? null,
  });
  return capabilities.analytics ? list : list.filter((m) => m.id !== 'apps');
});
const retention = computed(() => (details.value ? retentionParts(details.value.limits) : null));
const limitNote = computed(() => quotaLimitNote(meters.value, tier.value));
const seatsNote = computed(() => {
  if (!isOwner.value) return 'Pending invitations take member seats too; only owners see them.';
  return memberCount.value !== null && pendingCount.value ? `Pending invitations count: ${seatsLine(memberCount.value, pendingCount.value)}.` : null;
});
</script>

<template>
  <section class="card" data-testid="project-settings">
    <div class="card-h"><Icon name="settings" /><h3>Project settings</h3></div>
    <div class="card-b">
      <template v-if="isOwner">
        <label class="ps-l" :for="nameId">Project name</label>
        <form class="ps-form" novalidate :aria-busy="busy" data-testid="rename-project-form" @submit.prevent="save">
          <input
            :id="nameId"
            v-model="draft"
            class="inp"
            :class="{ err: !!error }"
            type="text"
            autocomplete="off"
            spellcheck="false"
            :readonly="busy"
            :aria-invalid="error ? 'true' : undefined"
            :aria-describedby="helpId"
            data-testid="project-name"
          />
          <button type="submit" class="btn primary" :disabled="!canSave" data-testid="project-name-save">
            <span v-if="busy" class="spin" aria-hidden="true" />{{ busy ? 'Saving…' : 'Save' }}
          </button>
          <span v-if="saved" class="saved" role="status" data-testid="project-name-saved"><Icon name="check" />Saved</span>
        </form>
        <div v-if="error" :id="helpId" class="f-err ps-help" data-testid="project-name-error">
          <Icon :name="waitSec > 0 ? 'clock' : 'warn'" size="sm" />
          <span>
            <span role="alert"><template v-if="error.lead"><b>{{ error.lead }}</b>{{ ' ' }}</template>{{ error.text }}</span>
            <!-- Outside the alert: a ticking counter would be re-announced every second. -->
            <span v-if="waitSec > 0"> Try again in <b>{{ wait.n }}</b> {{ wait.unit }}.</span>
          </span>
        </div>
        <p v-else :id="helpId" class="hint ps-help">Shown in the project switcher to every member. 1 to 100 characters.</p>
      </template>
      <template v-else>
        <span class="ps-l">Project name</span>
        <div class="ps-ro" data-testid="project-name-ro"><Icon name="lock" size="sm" />{{ project.name }}</div>
        <p class="hint ps-help" data-testid="project-owners-only">Only owners can rename or delete this project.</p>
      </template>

      <div class="sub-h">
        Plan &amp; quotas<b v-if="details" class="badge plain ml-auto" title="The plan of the project’s owner" data-testid="project-plan">{{ planName(tier) }}</b>
      </div>
      <p v-if="!details && detailsQuery.error" class="hint" role="status" data-testid="project-details-error">Couldn’t load the plan and quotas. They show up here once the server answers.</p>
      <p v-else-if="!details" class="hint" role="status">Loading the plan…</p>
      <template v-else>
        <div class="qgrid">
          <div v-for="m in meters" :key="m.id" class="q" :class="{ full: m.full }" :data-testid="`quota-${m.id}`">
            <span class="q-l">{{ m.label }}</span>
            <span class="q-v"><b>{{ m.used ?? '–' }}</b> / {{ m.max }}</span>
            <div class="meter" :class="{ warn: m.full }" aria-hidden="true"><i :style="{ width: `${m.pct}%` }" /></div>
          </div>
        </div>
        <p v-if="limitNote || seatsNote" class="hint q-note" data-testid="quota-note">
          <template v-if="limitNote"><b>{{ limitNote }}</b>{{ ' ' }}</template>{{ seatsNote }}
        </p>
        <dl class="kv2 plan">
          <dt>Ownership</dt>
          <dd data-testid="project-ownership">
            <span v-if="details.billing_owner"><b>You own this project</b> · its quotas come from your {{ planName(tier) }} plan</span>
            <span v-else>Billed to another account</span>
          </dd>
          <template v-if="capabilities.analytics">
            <dt>Analytics events</dt>
            <dd data-testid="project-events"><span><b>{{ formatCount(details.limits.analytics_daily_events) }}</b> events / app / day · resets 00:00 UTC</span></dd>
            <dt>Analytics retention</dt>
            <dd data-testid="project-retention"><span><b>{{ retention?.raw }}</b> of raw events · {{ retention?.rollups }} of daily rollups</span></dd>
          </template>
        </dl>
      </template>
    </div>
  </section>
</template>
