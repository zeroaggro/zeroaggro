<script setup lang="ts">
/**
 * The integration snippet of an app: the C# SDK, the C SDK or curl, with the app's key while it is
 * still readable (right after create or rotate) and a placeholder after that.
 */
import { computed, ref } from 'vue';
import { snippet, snippetText, SNIPPET_LANGS, type SnippetLang } from '../../domain/analyticsSnippet';
import CopyButton from './CopyButton.vue';

const props = defineProps<{ freshKey: string | null }>();
const lang = defineModel<SnippetLang>('lang', { default: 'csharp' });
const parts = computed(() => snippet(lang.value, props.freshKey));
const text = computed(() => snippetText(parts.value));
const code = ref<HTMLElement | null>(null);
</script>

<template>
  <div class="snip" data-testid="snippet">
    <div class="snip-h">
      <div class="seg sm" role="group" aria-label="Snippet language">
        <button
          v-for="l in SNIPPET_LANGS"
          :key="l.id"
          type="button"
          :class="{ on: lang === l.id }"
          :aria-pressed="lang === l.id"
          :data-testid="`snippet-${l.id}`"
          @click="lang = l.id"
        >
          {{ l.label }}
        </button>
      </div>
      <span class="spacer" />
      <CopyButton :text="text" :select="code" />
    </div>
    <pre ref="code" class="code" tabindex="0" data-testid="snippet-code"><span v-for="(p, i) in parts" :key="i" :class="p.tone">{{ p.text }}</span></pre>
    <p class="hint">
      <template v-if="freshKey">The snippet contains this app’s key.</template>
      <template v-else>ZeroAggro keeps only a hash of the key, so the snippet shows a placeholder. Paste the key you copied when it was created, or rotate it.</template>
      <template v-if="lang === 'csharp' || lang === 'c'"> Opt-in by default: the SDK sends nothing until the player accepts.</template>
    </p>
  </div>
</template>
