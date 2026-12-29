<script setup lang="ts">
/** The three steps of a passkey sign-up (mockup A2/A3): the mailed link, the passkey, signed in. */
const props = defineProps<{ on: 1 | 2 | 3 }>();
const STEPS = ['Email link', 'Passkey', 'Signed in'] as const;
const stateOf = (i: number) => (i + 1 === props.on ? 'on' : i + 1 < props.on ? 'done' : '');
</script>

<template>
  <ol class="pk-steps" aria-label="Sign-up steps" data-testid="signup-steps">
    <li v-for="(label, i) in STEPS" :key="label" :class="stateOf(i)" :aria-current="i + 1 === on ? 'step' : undefined">
      <i aria-hidden="true">{{ i + 1 < on ? '✓' : i + 1 }}</i>{{ label }}
    </li>
  </ol>
</template>
