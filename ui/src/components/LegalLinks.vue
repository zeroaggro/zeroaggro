<script setup lang="ts">
/**
 * Impressum · Datenschutz · Terms (domain/legal.ts). Callers render it only on the cloud
 * (logged out: the server kind; signed in: `capabilities.account`), never on a relay or the demo.
 */
import { LEGAL_LINKS, LEGAL_REL } from '../domain/legal';
</script>

<template>
  <nav class="legal" aria-label="Legal" data-testid="legal-links">
    <a v-for="l in LEGAL_LINKS" :key="l.id" :href="l.href" target="_blank" :rel="LEGAL_REL" :data-testid="`legal-${l.id}`">{{ l.label }}</a>
  </nav>
</template>
