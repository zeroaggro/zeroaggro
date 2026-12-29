<script setup lang="ts">
import { useNavCounts } from '../../composables/useNavCounts';
import type { ViewId, ViewInfo } from '../../router/views';
import Icon from '../Icon.vue';

defineProps<{ view: ViewId | null; /** The views this server serves (visibleViews). */ views: readonly ViewInfo[] }>();
const emit = defineEmits<{ navigate: [view: ViewId] }>();
const counts = useNavCounts();
</script>

<template>
  <nav class="tabs" aria-label="Views">
    <button
      v-for="v in views"
      :key="v.id"
      type="button"
      class="tab"
      :class="{ on: view === v.id }"
      :aria-current="view === v.id ? 'page' : undefined"
      @click="emit('navigate', v.id)"
    >
      <Icon :name="v.icon" />{{ v.short }}
      <span v-if="v.id === 'dashboard' && counts.dashboard" class="count" :title="counts.dashboard.label">{{ counts.dashboard.n }}</span>
    </button>
  </nav>
</template>
