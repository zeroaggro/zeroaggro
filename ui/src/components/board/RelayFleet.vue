<script setup lang="ts">
/** The relay's dashboard has no board: one calm summary of its own devices, from what it serves anyway. */
import { computed } from 'vue';
import type { Issue, Node } from '../../api/types';
import { fleetFromNodes, type BoardCatalog } from '../../domain/projectBoard';
import CardShell from './CardShell.vue';
import FleetBody from './FleetBody.vue';

const props = defineProps<{ projectId: string; nodes: readonly Node[]; open: readonly Issue[] }>();
const fleet = computed(() => fleetFromNodes(props.nodes, props.open));
const NONE: BoardCatalog = { devices: [], apps: [] };
</script>

<template>
  <section class="an ws pb" aria-label="LAN devices" data-testid="relay-fleet">
    <div class="board solo">
      <CardShell title="LAN Devices" kind="fleet_health" :series="[]" :catalog="NONE" :project-id="projectId" tag="lan devices">
        <FleetBody :fleet="fleet" :project-id="projectId" noun="LAN devices" />
      </CardShell>
    </div>
    <p class="cap-line"><span><b>Local Relay · LAN</b></span><span>Raw samples are kept for 48 h. Custom boards and apps live in ZeroAggro Cloud.</span></p>
  </section>
</template>
