<script setup lang="ts">
import { computed } from 'vue';
import type { Issue, Node } from '../../api/types';
import { versionBadge } from '../../domain/version';
import Icon from '../Icon.vue';

/** openIssues: the node's open issues, or null while they are loading or failed to load. */
const props = defineProps<{ node: Pick<Node, 'id' | 'agent_version' | 'update'>; openIssues: readonly Issue[] | null }>();
const badge = computed(() => versionBadge(props.node, props.openIssues));
</script>

<template>
  <span v-if="badge" class="badge ver" :class="badge.tone" :title="badge.detail" data-testid="ver-badge" :data-tone="badge.tone">
    <Icon v-if="badge.tone !== 'neutral'" :name="badge.tone" />
    <span class="ver-t" aria-hidden="true">{{ badge.text }}</span>
    <span class="sr-only">{{ badge.label }}</span>
  </span>
</template>
