<script setup lang="ts">
import { computed } from 'vue';
import type { Project } from '../api/types';
import Icon from './Icon.vue';

/** `memberCount` overrides the project's members when the caller knows them (cloud members list). */
const props = defineProps<{ project: Project; memberCount?: number }>();
const count = computed(() => props.memberCount ?? props.project.members?.length ?? null);
</script>

<template>
  <!-- Membership unknown (read API): no badge rather than a guessed "Private". -->
  <span v-if="count !== null && count > 1" class="scope shared" data-testid="scope-shared">
    <Icon name="users" /><span>Shared · {{ count }}<span class="scope-x"> members</span></span>
  </span>
  <span v-else-if="count !== null" class="scope"><Icon name="lock" /><span>Private</span></span>
</template>
