<script setup lang="ts">
import { computed } from 'vue';
import type { Severity } from '../api/types';
import { severityKey } from '../domain/severity';
import Icon from './Icon.vue';

const props = defineProps<{ severity: Severity }>();
const key = computed(() => severityKey(props.severity));
</script>

<template>
  <span class="sev" :class="`sev-${key}`"><Icon :name="key" /><span>{{ severity }}</span></span>
</template>
