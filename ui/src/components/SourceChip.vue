<script setup lang="ts">
import { computed } from 'vue';
import type { SourceType } from '../api/types';
import { sourceKindInfo } from '../domain/sourceKinds';
import Icon from './Icon.vue';

const props = defineProps<{ type: SourceType | null; label?: string }>();
const info = computed(() => sourceKindInfo(props.type));
</script>

<template>
  <span class="src"><Icon :name="info.icon" /><span>{{ label || info.label }}</span><slot /></span>
</template>
