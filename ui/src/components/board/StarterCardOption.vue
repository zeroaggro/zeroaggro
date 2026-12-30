<script setup lang="ts">
import { ref, useId, watch } from 'vue';
import type { DeviceRole } from '../../api/types';
import { useProjectBoardAccess } from '../../composables/useProjectBoardAccess';
import { readStarterCard, rememberStarterCard } from '../../state/starterCard';

defineProps<{ kind: DeviceRole | 'app'; busy: boolean }>();
const hints = {
  agent: 'Adds Fleet Health (if missing) and a CPU & RAM chart on first check-in.',
  relay: 'Adds Fleet Health if missing.',
  app: 'Adds a Sessions chart to the Dashboard.',
};
const labelId = useId();
const hintId = useId();
const { canEdit } = useProjectBoardAccess();
const checked = ref(readStarterCard());
watch(checked, rememberStarterCard);

// Check access again at submit time, including if the project changed while the form was open.
defineExpose({
  input: () => (canEdit.value && checked.value ? { add_starter_card: true } : {}),
});
</script>

<template>
  <label v-if="canEdit" class="chk">
    <input v-model="checked" type="checkbox" :aria-labelledby="labelId" :aria-describedby="hintId" :disabled="busy" data-testid="starter-card" />
    <span>
      <b :id="labelId">Add starter card to Dashboard</b>
      <span :id="hintId" class="d" data-testid="starter-card-hint">{{ hints[kind] }}</span>
    </span>
  </label>
</template>

<style scoped>
.chk input { accent-color: var(--fg); }
</style>
