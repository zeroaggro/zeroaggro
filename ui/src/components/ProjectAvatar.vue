<script setup lang="ts">
import type { Project } from '../api/types';
import { isShared, projectIcon } from '../domain/project';
import Icon from './Icon.vue';

defineProps<{ project: Pick<Project, 'members' | 'ui_meta'>; small?: boolean }>();
</script>

<template>
  <span class="proj-av" :class="{ shared: isShared(project), sm: small }"><Icon :name="projectIcon(project)" /></span>
</template>
