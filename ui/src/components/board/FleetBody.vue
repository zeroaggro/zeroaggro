<script setup lang="ts">
/** Every device of the project at a glance; also the relay's own summary of its LAN. */
import { computed } from 'vue';
import { RouterLink } from 'vue-router';
import type { FleetHealth } from '../../api/boardWire';
import { formatCount } from '../../domain/analytics';
import { fleetDeviceText, fleetDeviceTone, fleetFace } from '../../domain/projectBoard';
import { DEVICE_ROUTE } from '../../router/views';
import Icon from '../Icon.vue';
import type { IconName } from '../icons';

const props = defineProps<{ fleet: FleetHealth; projectId: string; noun?: string }>();
const face = computed(() => fleetFace(props.fleet, props.noun));
const ICON: Readonly<Record<string, IconName>> = { ok: 'check', warn: 'warn', crit: 'crit', pend: 'info' };
const devices = computed(() => props.fleet.devices.map((d) => ({ d, tone: fleetDeviceTone(d), text: fleetDeviceText(d) })));
</script>

<template>
  <div class="sc-hero txt" :data-tone="face.tone" data-testid="fleet-face">
    <Icon :name="ICON[face.tone]!" class="h-ic" :class="face.tone" /><b>{{ face.title }}</b>
  </div>
  <p class="sc-sub" data-testid="fleet-sub">{{ face.sub }}</p>
  <div v-if="fleet.total_devices" class="sc-body">
    <div class="fl-dots" role="list" aria-label="Devices">
      <span v-for="{ d, tone, text } in devices" :key="d.id" role="listitem">
        <RouterLink
          class="fl-d"
          :class="[tone, { rl: d.kind === 'relay' }]"
          :to="{ name: DEVICE_ROUTE, params: { projectId, deviceId: d.id } }"
          :title="`${d.name} · ${text}`"
          :aria-label="`${d.name}, ${text}`"
          data-testid="fleet-device"
        />
      </span>
    </div>
    <div class="fl-bar" aria-hidden="true"><i v-for="{ d, tone } in devices" :key="d.id" :class="tone" style="flex: 1" /></div>
    <div class="sc-strip three">
      <div class="sc-c"><span>Agents</span><b>{{ formatCount(fleet.agents) }}</b></div>
      <div class="sc-c"><span>Relays</span><b>{{ formatCount(fleet.relays) }}</b></div>
      <div class="sc-c"><span>Open issues</span><b data-testid="fleet-issues">{{ formatCount(fleet.open_issues) }}</b></div>
    </div>
  </div>
</template>
