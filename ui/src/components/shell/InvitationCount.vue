<script setup lang="ts">
/**
 * The count of invitations waiting for the signed-in user, on the project switcher (mockup B1).
 * Cloud only: `useMyInvitations` makes no request without `capabilities.account`.
 */
import { computed } from 'vue';
import { pendingInvitationsLabel } from '../../domain/team';
import { useMyInvitations } from '../../queries';

const query = useMyInvitations();
const n = computed(() => query.value.data?.length ?? 0);
</script>

<template>
  <template v-if="n > 0">
    <span class="dotn" aria-hidden="true" :title="pendingInvitationsLabel(n)" data-testid="invitation-count">{{ n }}</span>
    <span class="sr-only">, {{ pendingInvitationsLabel(n) }}</span>
  </template>
</template>
