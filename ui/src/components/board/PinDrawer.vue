<script setup lang="ts">
/** "Pin to Dashboard" outside the dashboard: the parent calls `open` with what is on screen, and the user adds it in the same drawer. */
import { ref } from 'vue';
import { useRouter } from 'vue-router';
import { changeOutcomeUnknown } from '../../api/errors';
import type { Project } from '../../api/types';
import { useNotice } from '../../composables/useNotice';
import type { CardSeed } from '../../domain/projectBoard';
import NoticeToast from '../analytics/NoticeToast.vue';
import CardDrawer from './CardDrawer.vue';

const props = defineProps<{ project: Project }>();
const emit = defineEmits<{
  /** `saved` is false when the user changed their mind or left; `mayExist` then tells whether a card was, or may have been, added all the same. */
  close: [saved: boolean, mayExist: Promise<boolean>];
}>();

const router = useRouter();
const { notice, notify, runNotice } = useNotice();
const seed = ref<CardSeed | null>(null);
let mayExist: Promise<boolean> = Promise.resolve(false);
function open(from: CardSeed) {
  seed.value = from;
  mayExist = Promise.resolve(false);
}
/** A refusal says nothing about an earlier try that went unanswered. */
function adding(request: Promise<unknown>) {
  const tries = [mayExist, request.then(() => true, changeOutcomeUnknown)];
  mayExist = Promise.all(tries).then((made) => made.includes(true));
}
function close(saved: boolean) {
  if (!seed.value) return;
  seed.value = null;
  emit('close', saved, mayExist);
}
function saved() {
  close(true);
  notify('Pinned to the dashboard.', { label: 'Open Dashboard', run: () => void router.push({ name: 'dashboard', params: { projectId: props.project.id } }) });
}
defineExpose({ open, close: () => close(false) });
</script>

<template>
  <CardDrawer v-if="seed" :project="project" :seed="seed" @close="close(false)" @adding="adding" @saved="saved" />
  <div v-if="notice" class="an"><NoticeToast :notice="notice" @action="runNotice" /></div>
</template>
