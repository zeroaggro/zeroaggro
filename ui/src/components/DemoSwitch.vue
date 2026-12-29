<script setup lang="ts">
defineProps<{ checked: boolean; label: string; title?: string }>();
const emit = defineEmits<{ toggle: [] }>();
</script>

<template>
  <button type="button" class="demo" role="switch" :aria-checked="checked" :title="title" @click="emit('toggle')">
    <em>DEMO</em>{{ label }}<span class="sw" />
  </button>
</template>
