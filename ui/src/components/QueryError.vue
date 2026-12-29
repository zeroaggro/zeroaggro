<script setup lang="ts">
import { describeApiError } from '../api/errors';

/** Error state for a failed query: bold title plus the described error. */
withDefaults(defineProps<{ title: string; error: unknown; framed?: boolean }>(), { framed: true });
</script>

<template>
  <div v-if="framed" class="list"><div class="none" role="alert"><b>{{ title }}</b>{{ describeApiError(error) }}</div></div>
  <div v-else class="none" role="alert"><b>{{ title }}</b>{{ describeApiError(error) }}</div>
</template>
