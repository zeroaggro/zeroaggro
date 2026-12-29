<script setup lang="ts">
defineProps<{ on: boolean; empty?: boolean }>();
</script>

<template>
  <button type="button" :class="{ on, empty }" :aria-pressed="on"><slot /></button>
</template>
