<script setup lang="ts">
/**
 * Invitations waiting for the signed-in user (approved mockup docs/mockups/zeroaggro-account.html,
 * B1), on top of Overview. Accept joins the project with the invited role; decline drops it. The
 * outcome replaces the row and stays after the refetch removes the invitation (kept here by
 * invitation id), so the user sees what happened. Cloud only: the parent mounts it when
 * `capabilities.account` is set. What a failure says is domain/team.ts.
 */
import { computed, nextTick, ref, watch } from 'vue';
import { RouterLink } from 'vue-router';
import type { ReceivedInvitation } from '../../api/types';
import { useApiContext } from '../../composables/useApi';
import { useNow } from '../../composables/live';
import { describeTeamError, expiryLabel, stripHeading, type TeamFailure } from '../../domain/team';
import { useAccount, useMyInvitations } from '../../queries';
import { invalidateQueries } from '../../queries/cache';
import Icon from '../Icon.vue';
import ProjectAvatar from '../ProjectAvatar.vue';

type Outcome = 'joined' | 'declined' | 'gone';

const { team, now: clock } = useApiContext();
const now = useNow();
const query = useMyInvitations();
const accountQuery = useAccount();
const email = computed(() => accountQuery.value.data?.user.email ?? null);

/** Rows in first-seen order: the pending invitations plus the answered ones the refetch dropped. */
const rows = ref<ReceivedInvitation[]>([]);
const outcomes = ref<Record<string, Outcome>>({});
const errors = ref<Record<string, TeamFailure>>({});
const busy = ref<Record<string, 'accept' | 'decline'>>({});
const root = ref<HTMLElement | null>(null);

watch(
  () => query.value.data,
  (live) => {
    if (!live) return;
    const byId = new Map(live.map((i) => [i.id, i]));
    // Answered rows stay, and so do rows still being answered: a refetch can land before the answer.
    const kept = rows.value.flatMap((r) => (byId.has(r.id) ? [byId.get(r.id)!] : outcomes.value[r.id] || busy.value[r.id] ? [r] : []));
    const known = new Set(kept.map((r) => r.id));
    rows.value = [...kept, ...live.filter((i) => !known.has(i.id))];
  },
  { immediate: true },
);

const pendingCount = computed(() => rows.value.filter((r) => !outcomes.value[r.id]).length);
const heading = computed(() => stripHeading(pendingCount.value, email.value));
/** The invitation's project has no icon or members yet: a neutral avatar. */
const AVATAR = { members: null } as const;

/** The answered buttons are gone: focus moves to the outcome note, which screen readers then read. */
async function focusOutcome(id: string) {
  await nextTick();
  const row = Array.from(root.value?.querySelectorAll<HTMLElement>('li.inv-i') ?? []).find((li) => li.dataset.id === id);
  row?.querySelector<HTMLElement>('.outcome')?.focus();
}

async function answer(inv: ReceivedInvitation, action: 'accept' | 'decline') {
  if (busy.value[inv.id]) return;
  busy.value = { ...busy.value, [inv.id]: action };
  const { [inv.id]: _cleared, ...rest } = errors.value;
  errors.value = rest;
  try {
    if (action === 'accept') await team.acceptInvitation(inv.id);
    else await team.declineInvitation(inv.id);
    outcomes.value = { ...outcomes.value, [inv.id]: action === 'accept' ? 'joined' : 'declined' };
    void focusOutcome(inv.id);
    // Projects (switcher), the account's memberships and this list refetch.
    invalidateQueries();
  } catch (err) {
    const f = describeTeamError(err, action, clock());
    if (f.gone) {
      outcomes.value = { ...outcomes.value, [inv.id]: 'gone' };
      void focusOutcome(inv.id);
      invalidateQueries();
    } else {
      errors.value = { ...errors.value, [inv.id]: f };
    }
  } finally {
    const { [inv.id]: _done, ...left } = busy.value;
    busy.value = left;
  }
}
</script>

<template>
  <section v-if="rows.length" ref="root" class="inv" aria-label="Invitations" data-testid="invitations">
    <div class="inv-h"><Icon name="mail" /><b data-testid="invitations-heading">{{ heading }}</b></div>
    <ul>
      <li v-for="inv in rows" :key="inv.id" class="inv-i" data-testid="invitation" :data-id="inv.id">
        <ProjectAvatar :project="AVATAR" />
        <div v-if="outcomes[inv.id] === 'joined'" class="ok-note outcome" role="status" tabindex="-1" data-testid="invitation-joined">
          <Icon name="check" size="sm" />
          <span>
            You joined <b>{{ inv.project.name }}</b> as <b>{{ inv.role }}</b>. It is in your project switcher now.
            <RouterLink :to="{ name: 'dashboard', params: { projectId: inv.project.id } }" data-testid="invitation-open">Open {{ inv.project.name }}</RouterLink>
          </span>
        </div>
        <div v-else-if="outcomes[inv.id] === 'declined'" class="neutral-note outcome" role="status" tabindex="-1" data-testid="invitation-declined">
          <Icon name="check" size="sm" /><span>Invitation to <b>{{ inv.project.name }}</b> declined.</span>
        </div>
        <div v-else-if="outcomes[inv.id] === 'gone'" class="neutral-note outcome" role="status" tabindex="-1" data-testid="invitation-gone">
          <Icon name="info" size="sm" />
          <span><b>This invitation is no longer available.</b> It may have expired, been revoked or already been used. Ask the project’s owner for a new one.</span>
        </div>
        <template v-else>
          <div class="inv-t">
            <b>{{ inv.project.name }}</b>
            <span data-testid="invitation-line">
              <template v-if="inv.invited_by_email">{{ inv.invited_by_email }} invited you as </template><template v-else>You were invited as </template><b>{{ inv.role }}</b> · {{ expiryLabel(inv.expires_at, now).text }}
            </span>
          </div>
          <div class="inv-a">
            <button type="button" class="btn ghost" :disabled="!!busy[inv.id]" :aria-label="`Decline the invitation to ${inv.project.name}`" data-testid="invitation-decline" @click="answer(inv, 'decline')">Decline</button>
            <button type="button" class="btn primary" :disabled="!!busy[inv.id]" :aria-label="busy[inv.id] === 'accept' ? `Joining ${inv.project.name}…` : `Accept the invitation to ${inv.project.name}`" data-testid="invitation-accept" @click="answer(inv, 'accept')">
              <template v-if="busy[inv.id] === 'accept'"><span class="spin" aria-hidden="true" />Joining…</template><template v-else>Accept</template>
            </button>
          </div>
          <div v-if="errors[inv.id]" class="err-note" data-testid="invitation-error">
            <Icon name="warn" size="sm" /><span role="alert">{{ errors[inv.id]!.text }}</span>
          </div>
        </template>
      </li>
    </ul>
    <div class="inv-f">Accepting adds you to that project only. Projects never see each other’s data.</div>
  </section>
</template>
