<script setup lang="ts">
/**
 * One sink on Sinks & Routing (approved mockup docs/mockups/zeroaggro-sinks.html, card()): type
 * icon, name and target, route tags and threshold, health, the on/off switch, edit (view for a
 * read-only user) and delete. Telegram sinks expand to their channel details. A relay's sink lives
 * in its config file: the same row without controls or details.
 */
import { computed, ref } from 'vue';
import type { Issue, Sink } from '../../api/types';
import { formatMessageAge } from '../../domain/format';
import { severityKey } from '../../domain/severity';
import {
  minSeverityBadge,
  nextRotation,
  receivesEveryTag,
  ROTATE_AT_HOURS,
  sinkDisplayName,
  sinkHealth,
  sinkMessages,
  sinkSummary,
  sinkTypeInfo,
  TELEGRAM_DELETE_LIMIT_HOURS,
} from '../../domain/sinks';
import Icon from '../Icon.vue';

const props = defineProps<{ sink: Sink; open: readonly Issue[]; canEdit: boolean; now: number; toggling: boolean }>();
const emit = defineEmits<{ toggle: []; edit: []; delete: [] }>();

const info = computed(() => sinkTypeInfo(props.sink.type));
const name = computed(() => sinkDisplayName(props.sink));
const health = computed(() => sinkHealth(props.sink, props.open, props.now));
const minBadge = computed(() => minSeverityBadge(props.sink.min_severity));
const expanded = ref(false);
const messages = computed(() => sinkMessages(props.sink, props.open));
const rotation = computed(() => nextRotation(messages.value));
const rotateBarPct = (ROTATE_AT_HOURS / TELEGRAM_DELETE_LIMIT_HOURS) * 100;
const switchDisabled = computed(() => !props.canEdit || props.toggling);

function toggle() {
  if (!switchDisabled.value) emit('toggle');
}
</script>

<template>
  <section class="card sk" :class="{ off: !sink.enabled, open: expanded }" data-testid="sink-card" :data-sink-id="sink.id">
    <div class="sk-row">
      <div class="s-name">
        <span class="s-ic"><Icon :name="info.icon" /></span>
        <span class="s-txt"><b :class="{ mono: sink.type === 'telegram' && name.startsWith('#') }">{{ name }}</b><span>{{ sinkSummary(sink) }}</span></span>
      </div>
      <div class="sk-meta">
        <div class="sk-tags">
          <span v-for="t in sink.route_tags" :key="t" class="tag">{{ t }}</span>
          <span v-if="receivesEveryTag(sink)" class="tag untagged" title="A sink without route tags gets every issue">every tag</span>
          <span v-if="sink.relay?.fallback" class="tag untagged" title="Gets every issue that no Telegram route matches">unmatched</span>
          <span v-if="minBadge" class="minsev" :class="severityKey(sink.min_severity)" :title="`Minimum severity: ${sink.min_severity}`"
            ><Icon :name="severityKey(sink.min_severity)" />{{ minBadge }}</span
          >
        </div>
        <div class="hl" :class="health.tone" data-testid="sink-health"><b>{{ health.title }}</b><span>{{ health.sub }}</span></div>
      </div>
      <div v-if="!sink.relay" class="sk-acts">
        <button
          type="button"
          class="tsw"
          role="switch"
          :aria-checked="sink.enabled"
          :aria-disabled="switchDisabled || undefined"
          :aria-label="`${name} ${sink.enabled ? 'on' : 'off'}`"
          :title="canEdit ? (sink.enabled ? 'Turn off' : 'Turn on') : 'Read-only'"
          data-testid="sink-toggle"
          @click="toggle"
        >
          <span v-if="toggling" class="spin" aria-hidden="true" /><span v-else class="sw" /><span class="tsw-l">{{ sink.enabled ? 'On' : 'Off' }}</span>
        </button>
        <button type="button" class="icon-btn" :title="canEdit ? 'Edit' : 'View settings'" :aria-label="`${canEdit ? 'Edit' : 'View'} ${name}`" data-testid="sink-edit" @click="emit('edit')">
          <Icon :name="canEdit ? 'edit' : 'eye'" />
        </button>
        <button v-if="canEdit" type="button" class="icon-btn" title="Delete" :aria-label="`Delete ${name}`" data-testid="sink-delete" @click="emit('delete')">
          <Icon name="trash" />
        </button>
      </div>
    </div>

    <template v-if="sink.type === 'telegram' && !sink.relay">
      <button type="button" class="sk-more" :aria-expanded="expanded" @click="expanded = !expanded">
        <Icon name="chev" size="sm" class="chev" />Telegram details · auto-delete, {{ ROTATE_AT_HOURS }}h rotation, channel preview
      </button>
      <div v-if="expanded" class="sink" data-testid="telegram-details">
        <div class="sink-l">
          <div class="feat">
            <span class="s-ic"><Icon name="trash" /></span><b>Auto-Delete on Resolve</b><span class="badge on"><Icon name="check" />Always</span>
            <p>A resolved issue’s message is deleted. The channel holds standing issues only — an empty channel means all green.</p>
          </div>
          <div class="feat">
            <span class="s-ic"><Icon name="rotate" /></span><b>{{ ROTATE_AT_HOURS }}h Silent Rotation</b><span class="badge on"><Icon name="check" />Always</span>
            <p>
              Telegram refuses deletes after {{ TELEGRAM_DELETE_LIMIT_HOURS }}h, so long-standing messages are re-posted silently at {{ ROTATE_AT_HOURS }}h and the old one removed.
              <template v-if="rotation">Next here in {{ rotation.inHours }}h: “{{ rotation.issue.title }}”.</template>
              <template v-else>Nothing to rotate right now.</template>
            </p>
            <div
              class="rot"
              role="img"
              :aria-label="`Messages rotate at ${ROTATE_AT_HOURS} hours, before Telegram's ${TELEGRAM_DELETE_LIMIT_HOURS} hour delete limit`"
              :style="{ '--rot': `${rotateBarPct}%` }"
            >
              <div class="rot-bar" /><span class="a">posted</span><span class="b"><b>rotate at {{ ROTATE_AT_HOURS }}h</b> · Telegram limit {{ TELEGRAM_DELETE_LIMIT_HOURS }}h</span>
            </div>
          </div>
          <div class="feat">
            <span class="s-ic"><Icon name="bell" /></span><b>Loud on critical only</b><span />
            <p>New <span class="mono">warn</span> and <span class="mono">info</span> issues post silently and are edited in place. Only an escalation to <span class="mono">critical</span> notifies again.</p>
          </div>
        </div>
        <div class="sink-r">
          <div class="chan-h"><Icon name="send" size="sm" /><b class="mono">{{ name }}</b> right now<span class="r">{{ messages.length }} standing</span></div>
          <div v-if="messages.length" class="bubbles">
            <div v-for="i in messages" :key="i.id" class="bubble" :class="`sev-${severityKey(i.severity)}`">
              <div class="bubble-t"><Icon :name="severityKey(i.severity)" />{{ i.title }}</div>
              <p v-if="i.detail">{{ i.detail.split(' · ').slice(0, 2).join(' · ') }}</p>
              <div class="bubble-f">
                <span><Icon :name="i.ui_meta?.loud ? 'bell' : 'bell-off'" size="sm" />{{ i.ui_meta?.loud ? 'loud' : 'silent' }}</span>
                <template v-if="i.ui_meta?.message_age_hours !== undefined">
                  <span><template v-if="i.ui_meta?.rotations">rotated {{ i.ui_meta.rotations }}× · </template>msg age {{ formatMessageAge(i.ui_meta.message_age_hours) }}</span>
                  <span class="age-bar" :title="`Rotates at ${ROTATE_AT_HOURS}h`"><i :style="{ width: `${Math.max(2, (i.ui_meta.message_age_hours / ROTATE_AT_HOURS) * 100)}%` }" /></span>
                  <span>rotates at {{ ROTATE_AT_HOURS }}h</span>
                </template>
              </div>
            </div>
          </div>
          <div v-else class="chan-empty">
            <b><Icon name="check" />Channel is empty</b>No standing issues for this sink. Every earlier message was deleted on resolve.
          </div>
        </div>
      </div>
    </template>
  </section>
</template>
