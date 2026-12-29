<script setup lang="ts">
import type { Project } from '../../api/types';
import Icon from '../Icon.vue';

defineProps<{ project: Project; lastResolve: string | null; /** Nothing is connected to the project yet. */ fresh?: boolean; /** One line above the project's board instead of the whole page. */ slim?: boolean }>();
</script>

<template>
  <section class="clear" :class="{ slim }" aria-live="polite" data-testid="all-clear">
    <svg class="clear-art" viewBox="0 0 168 168" aria-hidden="true">
      <rect class="ring r3" x="23" y="3" width="122" height="162" rx="61" />
      <rect class="ring r2" x="41" y="21" width="86" height="126" rx="43" />
      <rect class="ring r1" x="59" y="40" width="50" height="88" rx="25" />
      <circle class="core" cx="84" cy="84" r="7.5" />
    </svg>
    <div class="clear-t">
      <h2>All clear <span>·</span> Zero Aggro</h2>
      <p>Nothing is pulling aggro in <b>{{ project.name }}</b>. {{ fresh ? 'Nothing reports to it yet.' : 'Its Telegram channels are empty too.' }}</p>
    </div>
    <div class="clear-stats">
      <span v-if="project.source_count !== null"><Icon name="sources" size="sm" />{{ project.source_count }} sources reporting</span>
      <span v-if="lastResolve"><Icon name="check" size="sm" />last resolve {{ lastResolve }}</span>
      <span v-if="project.node_count !== null" data-testid="all-clear-nodes"><Icon name="server" size="sm" />{{ project.node_count }} {{ project.node_count === 1 ? 'device' : 'devices' }}</span>
    </div>
  </section>
</template>
