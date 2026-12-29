<script setup lang="ts">
/** The danger card at the bottom of Team & Settings (owners, cloud only): opens the delete dialog. */
import { nextTick, ref } from 'vue';
import type { Project } from '../../api/types';
import { useMembers } from '../../queries';
import Icon from '../Icon.vue';
import DeleteProjectDialog from './DeleteProjectDialog.vue';

const props = defineProps<{ project: Project }>();
const members = useMembers(() => props.project.id);
const open = ref(false);
const trigger = ref<HTMLButtonElement | null>(null);
async function close() {
  open.value = false;
  await nextTick();
  trigger.value?.focus();
}
</script>

<template>
  <section class="card danger" data-testid="delete-project">
    <div class="card-h"><Icon name="trash" /><h3>Delete project</h3></div>
    <div class="card-b">
      <p>
        Deletes <b>{{ project.name }}</b> with its agents, sources, sinks, analytics apps and everything they stored<template v-if="(members.data?.length ?? 0) > 1">, for
          every member</template>. This can’t be undone. Your account and your other projects stay as they are.
      </p>
      <div class="set-acts">
        <button ref="trigger" type="button" class="btn danger" aria-haspopup="dialog" data-testid="delete-project-open" @click="open = true"><Icon name="trash" />Delete project…</button>
      </div>
    </div>
    <DeleteProjectDialog v-if="open" :project-id="project.id" :project-name="project.name" @close="close" />
  </section>
</template>
