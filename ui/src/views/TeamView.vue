<script setup lang="ts">
import { computed } from 'vue';
import Icon from '../components/Icon.vue';
import ScopeBadge from '../components/ScopeBadge.vue';
import DeleteProjectCard from '../components/projects/DeleteProjectCard.vue';
import ProjectSettingsCard from '../components/projects/ProjectSettingsCard.vue';
import AgentTokensCard from '../components/team/AgentTokensCard.vue';
import MembersCard from '../components/team/MembersCard.vue';
import { useApiContext } from '../composables/useApi';
import { useCurrentProject } from '../composables/useCurrentProject';
import { useProjects } from '../queries';
import { initials } from '../domain/format';
import { isShared } from '../domain/project';
import { INGEST_ORIGIN } from '../domain/sinks';

const { capabilities } = useApiContext();
const { projectId, project } = useCurrentProject();
const projects = useProjects();
const shared = computed(() => !!project.value && isShared(project.value));
const privateProject = computed(() => (projects.value.data ?? []).find((p) => p.id !== projectId.value && p.members !== null && !isShared(p)) ?? null);
</script>

<template>
  <div class="vh">
    <div class="vh-t">
      <h1>Team &amp; Settings</h1>
      <p>Access is per project. Nothing here is shared with any other project.</p>
    </div>
  </div>
  <!-- Cloud: its settings, members and deletion (#249). -->
  <div v-if="project && capabilities.account" class="team">
    <div class="team-col">
      <ProjectSettingsCard :project="project" />
      <AgentTokensCard :project="project" />
    </div>
    <div class="team-col"><MembersCard :project="project" /></div>
    <DeleteProjectCard v-if="project.role === 'owner'" :project="project" />
  </div>
  <div v-else-if="project" class="grid2">
    <!-- Fixture mode: the demo's members. The relay has none. -->
    <section v-if="project.members" class="card" data-testid="members">
      <div class="card-h"><Icon name="users" /><h3>Members</h3><span class="ml-auto"><ScopeBadge :project="project" /></span></div>
      <div class="card-b">
        <ul class="rows">
          <li v-for="(m, i) in project.members" :key="m.user_id" class="member">
            <span class="avatar" :class="{ b: i > 0 }">{{ initials(m.name) }}</span>
            <span>
              <b>{{ m.name }}<span v-if="m.is_you" class="dim font-[450]"> (you)</span></b>
              <span>{{ m.role === 'owner' ? 'Billing attaches to the owner’s plan' : 'Invited member · needs no paid plan' }}</span>
            </span>
            <span class="role">{{ m.role }}</span>
          </li>
        </ul>
        <div class="set-acts"><button type="button" class="btn" aria-disabled="true" title="Invites arrive with the Cloud API"><Icon name="plus" />Invite member</button></div>
        <p class="mt-3">
          <template v-if="shared"><b>Shared project.</b> {{ project.members.length === 2 ? 'Both' : `All ${project.members.length}` }} members see every node, source, sink and standing issue here<template v-if="privateProject"> — and nothing from <b>{{ privateProject.name }}</b></template>.</template>
          <template v-else><b>Private project.</b> Only you can see these nodes, sources and sinks. Inviting someone turns it into a shared project.</template>
        </p>
      </div>
    </section>
    <AgentTokensCard :project="project" />
    <!-- Relay attachment is connection config; without a connection endpoint "none" is unknown, not false. -->
    <section v-if="project.relay_url || capabilities.connectionEndpoint" class="card">
      <div class="card-h"><Icon name="lan" /><h3>Local Relay failover</h3></div>
      <div class="card-b">
        <p v-if="!project.relay_url">No relay is attached to this project. Its agents report to Cloud only, so LAN Mode shows the last synced state.</p>
        <template v-else>
          <div class="field"><label>Saved relay URL (used by the installed PWA when Cloud is unreachable)</label><div>{{ project.relay_url }}</div></div>
          <p class="mt-3">Agents fail over from <span class="mono">{{ INGEST_ORIGIN }}</span> to the relay on their own. The dashboard offers a one-tap switch instead of redirecting silently.</p>
        </template>
      </div>
    </section>
  </div>
</template>
