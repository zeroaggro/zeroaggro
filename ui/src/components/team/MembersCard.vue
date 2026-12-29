<script setup lang="ts">
/**
 * The cloud project's members (approved mockup docs/mockups/zeroaggro-account.html, B2): listed by
 * email. Owners change roles (saved on select), remove members after a confirm, invite by email
 * and revoke pending invitations; editors and viewers only read the list. Cloud only: the parent
 * mounts it when `capabilities.account` is set. What a failure says is domain/team.ts.
 */
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue';
import type { PendingInvitation, Project, ProjectRole, TeamMember } from '../../api/types';
import { useApiContext } from '../../composables/useApi';
import { useCountdown } from '../../composables/useCountdown';
import { useNow } from '../../composables/live';
import { emailInitials } from '../../domain/account';
import { formatDate, toMs } from '../../domain/format';
import { waitParts } from '../../domain/password';
import { describeTeamError, INVALID_EMAIL, looksLikeEmail, pendingInvitationLine, type TeamFailure } from '../../domain/team';
import { seatsFullText } from '../../domain/projects';
import { useAccount, useMembers, usePendingInvitations, useProjectDetails } from '../../queries';
import { invalidateQueries } from '../../queries/cache';
import Icon from '../Icon.vue';
import QueryError from '../QueryError.vue';
import RemoveMemberDialog from './RemoveMemberDialog.vue';
import ScopeBadge from '../ScopeBadge.vue';

const props = defineProps<{ project: Project }>();

const ROLES: readonly ProjectRole[] = ['owner', 'editor', 'viewer'];
/** The invite form's order: the usual choice first. */
const INVITE_ROLES: readonly ProjectRole[] = ['editor', 'viewer', 'owner'];
const SAVED_MS = 2500;

const { team, now: clock } = useApiContext();
const now = useNow();
const projectId = computed(() => props.project.id);
const isOwner = computed(() => props.project.role === 'owner');
const membersQuery = useMembers(projectId);
const pendingQuery = usePendingInvitations(projectId, isOwner);
const accountQuery = useAccount();
/** Null until /me loads: no row gets a Remove button then, so owners can't remove themselves by mistake. */
const meId = computed(() => accountQuery.value.data?.user.id ?? null);
const members = computed<TeamMember[]>(() => membersQuery.value.data ?? []);
const pending = computed<PendingInvitation[]>(() => pendingQuery.value.data ?? []);

const joined = (m: TeamMember) => {
  const ms = toMs(m.joined_at);
  return ms === null ? '' : `Joined ${formatDate(ms)}`;
};
const pendingLine = (inv: PendingInvitation) => pendingInvitationLine(inv, meId.value, members.value, now.value);

/* ───────── Roles and removal ───────── */
/** Roles chosen in a select: shown until the refetched list has them (or reverted on failure). */
const roleDraft = ref<Record<string, ProjectRole>>({});
const roleBusy = ref<Record<string, boolean>>({});
const savedFor = ref<string | null>(null);
const memberError = ref<TeamFailure | null>(null);
let savedTimer: ReturnType<typeof setTimeout> | null = null;

const roleOf = (m: TeamMember) => roleDraft.value[m.user_id] ?? m.role;

// A refetched list carries the saved roles: drop the drafts that are not in flight.
watch(
  () => membersQuery.value.data,
  () => {
    roleDraft.value = Object.fromEntries(Object.entries(roleDraft.value).filter(([id]) => roleBusy.value[id]));
  },
);

function fail(err: unknown, action: 'role' | 'remove'): TeamFailure {
  return describeTeamError(err, action, clock(), { projectName: props.project.name });
}

async function changeRole(m: TeamMember, role: ProjectRole) {
  if (role === roleOf(m)) return;
  roleDraft.value = { ...roleDraft.value, [m.user_id]: role };
  roleBusy.value = { ...roleBusy.value, [m.user_id]: true };
  memberError.value = null;
  try {
    await team.setMemberRole(projectId.value, m.user_id, role);
    savedFor.value = m.user_id;
    if (savedTimer) clearTimeout(savedTimer);
    savedTimer = setTimeout(() => (savedFor.value = null), SAVED_MS);
    invalidateQueries();
  } catch (err) {
    const { [m.user_id]: _reverted, ...rest } = roleDraft.value;
    roleDraft.value = rest;
    memberError.value = fail(err, 'role');
  } finally {
    const { [m.user_id]: _done, ...rest } = roleBusy.value;
    roleBusy.value = rest;
  }
}

const removing = ref<TeamMember | null>(null);
const removeBusy = ref(false);
const memberList = ref<HTMLElement | null>(null);
/** The Remove button that opened the dialog: focus goes back to it when the dialog closes. */
let removeTrigger: HTMLElement | null = null;

function askRemove(m: TeamMember, e: Event) {
  memberError.value = null;
  removeTrigger = e.currentTarget instanceof HTMLElement ? e.currentTarget : null;
  removing.value = m;
}

/** Closes the dialog and puts focus back: on the trigger, or on the list when its row is going away. */
async function endRemove(removed: boolean) {
  removing.value = null;
  await nextTick();
  const back = !removed && removeTrigger?.isConnected ? removeTrigger : memberList.value;
  removeTrigger = null;
  back?.focus();
}

function closeRemove() {
  if (!removeBusy.value) void endRemove(false);
}

async function confirmRemove() {
  const m = removing.value;
  if (!m || removeBusy.value) return;
  removeBusy.value = true;
  let removed = false;
  try {
    await team.removeMember(projectId.value, m.user_id);
    removed = true;
    invalidateQueries();
  } catch (err) {
    memberError.value = fail(err, 'remove');
  } finally {
    removeBusy.value = false;
    await endRemove(removed);
  }
}

/* ───────── Invitations ───────── */
const inviteEmail = ref('');
const inviteRole = ref<ProjectRole>('editor');
const inviteBusy = ref(false);
const inviteError = ref<TeamFailure | null>(null);
const sentTo = ref<string | null>(null);
const sentId = ref<string | null>(null);
const { seconds: waitSec, start: startWait } = useCountdown(clock);
const wait = computed(() => waitParts(waitSec.value));
/** Every seat of the plan is taken (pending invitations count): why nobody can be invited now. */
const detailsQuery = useProjectDetails(projectId);
const seatsFull = computed(() => {
  const d = detailsQuery.value.data;
  if (!d || !membersQuery.value.data || !pendingQuery.value.data) return null;
  return seatsFullText(members.value.length + pending.value.length, d.limits.max_members, d.project.plan_tier);
});
const inviteBlocked = computed(() => inviteBusy.value || waitSec.value > 0 || seatsFull.value !== null);

async function invite() {
  if (inviteBlocked.value) return;
  const email = inviteEmail.value.trim();
  sentTo.value = null;
  sentId.value = null;
  if (!looksLikeEmail(email)) {
    inviteError.value = { lead: '', text: INVALID_EMAIL, retryAt: null, gone: false };
    return;
  }
  inviteBusy.value = true;
  inviteError.value = null;
  try {
    const inv = await team.invite(projectId.value, email, inviteRole.value);
    sentTo.value = inv.email || email;
    sentId.value = inv.id;
    inviteEmail.value = '';
    invalidateQueries();
  } catch (err) {
    const f = describeTeamError(err, 'invite', clock(), { projectName: props.project.name, email, members: members.value });
    inviteError.value = f;
    startWait(f.retryAt);
  } finally {
    inviteBusy.value = false;
  }
}

const revokeBusy = ref<string | null>(null);
const pendingError = ref<TeamFailure | null>(null);

async function revoke(inv: PendingInvitation) {
  if (revokeBusy.value) return;
  revokeBusy.value = inv.id;
  pendingError.value = null;
  try {
    await team.revokeInvitation(projectId.value, inv.id);
    if (sentId.value === inv.id) sentTo.value = sentId.value = null;
    invalidateQueries();
  } catch (err) {
    const f = describeTeamError(err, 'revoke', clock(), { projectName: props.project.name });
    // Already gone: the refetch drops it from the list, which is what Revoke wanted.
    if (f.gone) invalidateQueries();
    else pendingError.value = f;
  } finally {
    revokeBusy.value = null;
  }
}

onBeforeUnmount(() => {
  if (savedTimer) clearTimeout(savedTimer);
});
</script>

<template>
  <section class="card" data-testid="team-members">
    <div class="card-h"><Icon name="users" /><h3>Members</h3><span class="ml-auto"><ScopeBadge :project="project" :member-count="membersQuery.data?.length" /></span></div>
    <div class="card-b">
      <QueryError v-if="membersQuery.error" title="Couldn’t load the members" :error="membersQuery.error" :framed="false" />
      <p v-else-if="membersQuery.loading && !membersQuery.data" class="f-help" data-testid="members-loading">Loading members…</p>
      <ul v-else ref="memberList" class="rows" tabindex="-1" aria-label="Members" data-testid="member-list">
        <li v-for="(m, i) in members" :key="m.user_id" class="m-row" data-testid="member" :data-user="m.user_id">
          <span class="avatar" :class="{ b: i > 0 }">{{ emailInitials(m.email) }}</span>
          <span class="m-t">
            <b>{{ m.email }}<span v-if="m.user_id === meId" class="dim font-[450]"> (you)</span></b>
            <span>{{ joined(m) }}</span>
          </span>
          <span v-if="isOwner" class="m-acts">
            <span v-if="savedFor === m.user_id" class="saved" role="status" data-testid="member-saved"><Icon name="check" />Saved</span>
            <select
              class="sel"
              :aria-label="`Role of ${m.email}`"
              :value="roleOf(m)"
              :disabled="roleBusy[m.user_id]"
              data-testid="member-role"
              @change="changeRole(m, ($event.target as HTMLSelectElement).value as ProjectRole)"
            >
              <option v-for="r in ROLES" :key="r" :value="r">{{ r }}</option>
            </select>
            <button
              v-if="meId !== null && m.user_id !== meId"
              type="button"
              class="icon-btn"
              title="Remove from project"
              :aria-label="`Remove ${m.email}`"
              data-testid="member-remove"
              @click="askRemove(m, $event)"
            >
              <Icon name="trash" />
            </button>
          </span>
          <template v-else><span /><span class="role" data-testid="member-role-ro">{{ m.role }}</span></template>
        </li>
      </ul>
      <div v-if="memberError" class="err-note team-note" data-testid="member-error">
        <Icon name="warn" size="sm" /><span role="alert"><template v-if="memberError.lead"><b>{{ memberError.lead }}</b>{{ ' ' }}</template>{{ memberError.text }}</span>
      </div>

      <template v-if="isOwner">
        <div class="sub-h">Invite someone</div>
        <form class="invite" novalidate :aria-busy="inviteBusy" data-testid="invite-form" @submit.prevent="invite">
          <input
            v-model="inviteEmail"
            class="inp"
            type="email"
            placeholder="name@example.com"
            aria-label="Email to invite"
            autocomplete="off"
            :disabled="seatsFull !== null"
            data-testid="invite-email"
          />
          <select v-model="inviteRole" class="sel" aria-label="Role for the invitation" :disabled="seatsFull !== null" data-testid="invite-role">
            <option v-for="r in INVITE_ROLES" :key="r" :value="r">{{ r }}</option>
          </select>
          <button type="submit" class="btn primary" :disabled="inviteBlocked" data-testid="invite-submit">
            <span v-if="inviteBusy" class="spin" aria-hidden="true" /><Icon v-else name="send" />Send invitation
          </button>
          <span v-if="inviteError" class="f-err" data-testid="invite-error">
            <Icon :name="waitSec > 0 ? 'clock' : 'warn'" />
            <span>
              <span role="alert"><template v-if="inviteError.lead"><b>{{ inviteError.lead }}</b>{{ ' ' }}</template>{{ inviteError.text }}</span>
              <!-- Outside the alert: a ticking counter would be re-announced every second. -->
              <span v-if="waitSec > 0" data-testid="invite-wait"> Try again in <b>{{ wait.n }}</b> {{ wait.unit }}.</span>
            </span>
          </span>
        </form>
        <div v-if="sentTo" class="ok-note team-note" role="status" data-testid="invite-sent">
          <Icon name="check" size="sm" /><span>Invitation sent to <b>{{ sentTo }}</b>. They sign in or create an account with that address, then accept it. It waits below until then.</span>
        </div>
        <p v-if="seatsFull" class="guard-line" data-testid="seats-full"><Icon name="users" size="sm" /><span>{{ seatsFull }}</span></p>
        <p v-else-if="!sentTo" class="f-help team-note">We mail the address the same invitation whether or not it has an account. It expires after 7 days.</p>

        <div class="sub-h">Pending invitations <span data-testid="pending-count">{{ pending.length }}</span></div>
        <QueryError v-if="pendingQuery.error" title="Couldn’t load the pending invitations" :error="pendingQuery.error" :framed="false" />
        <ul v-else class="rows" data-testid="pending-list">
          <li
            v-for="inv in pending"
            :key="inv.id"
            class="p-row"
            :class="{ 'm-row hl': inv.id === sentId }"
            data-testid="pending"
            :data-id="inv.id"
          >
            <span class="avatar"><Icon name="mail" size="sm" /></span>
            <span class="m-t">
              <b>{{ inv.email }}</b>
              <span :class="{ soon: pendingLine(inv).soon }" data-testid="pending-line">{{ pendingLine(inv).text }}</span>
            </span>
            <span class="role">{{ inv.role }}</span>
            <span class="m-acts">
              <button type="button" class="btn ghost" :disabled="revokeBusy === inv.id" :aria-label="`Revoke the invitation for ${inv.email}`" data-testid="pending-revoke" @click="revoke(inv)">
                Revoke
              </button>
            </span>
          </li>
        </ul>
        <div v-if="pendingError" class="err-note team-note" data-testid="pending-error">
          <Icon name="warn" size="sm" /><span role="alert"><template v-if="pendingError.lead"><b>{{ pendingError.lead }}</b>{{ ' ' }}</template>{{ pendingError.text }}</span>
        </div>
      </template>
      <p v-else class="f-help team-note" data-testid="owners-only">Only owners can invite people and change roles.</p>
    </div>

    <Teleport to="body">
      <RemoveMemberDialog v-if="removing" :member="removing" :project-name="project.name" :busy="removeBusy" @cancel="closeRemove" @confirm="confirmRemove" />
    </Teleport>
  </section>
</template>
