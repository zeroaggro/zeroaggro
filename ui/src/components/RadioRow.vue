<script setup lang="ts" generic="T extends string">
/** A radio group drawn as buttons: one tab stop, and the arrow keys move the choice past disabled ones. */
import { nextTick, ref } from 'vue';

const props = defineProps<{ label: string; options: readonly { id: T; disabled?: boolean }[]; modelValue: T; buttonClass?: string; testid: string }>();
const emit = defineEmits<{ 'update:modelValue': [id: T] }>();

const root = ref<HTMLElement | null>(null);
function step(dir: 1 | -1) {
  const list = props.options.filter((o) => !o.disabled || o.id === props.modelValue);
  const at = list.findIndex((o) => o.id === props.modelValue);
  const next = list[(at + dir + list.length) % list.length];
  if (!next) return;
  emit('update:modelValue', next.id);
  void nextTick(() => root.value?.querySelector<HTMLElement>('[aria-checked="true"]')?.focus());
}
</script>

<template>
  <div ref="root" role="radiogroup" :aria-label="label" @keydown.down.prevent="step(1)" @keydown.right.prevent="step(1)" @keydown.up.prevent="step(-1)" @keydown.left.prevent="step(-1)">
    <button
      v-for="o in options"
      :key="o.id"
      type="button"
      role="radio"
      :class="[buttonClass, { on: o.id === modelValue }]"
      :aria-checked="o.id === modelValue"
      :tabindex="o.id === modelValue ? 0 : -1"
      :disabled="o.disabled"
      :data-testid="`${testid}-${o.id}`"
      @click="emit('update:modelValue', o.id)"
    >
      <slot :id="o.id" :disabled="o.disabled" />
    </button>
  </div>
</template>
