<script setup lang="ts">
import type { NoticeAction } from '../../composables/useNotice';
import Icon from '../Icon.vue';

defineProps<{ notice: { msg: string; action?: NoticeAction } }>();
const emit = defineEmits<{ action: [] }>();
</script>

<template>
  <div class="toast" role="status" data-testid="an-toast">
    <Icon name="check" size="sm" />{{ notice.msg }}
    <button v-if="notice.action" type="button" data-testid="an-toast-action" @click="emit('action')">{{ notice.action.label }}</button>
  </div>
</template>
