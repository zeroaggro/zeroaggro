<script setup lang="ts">
/**
 * Top-level gate: in http mode the dashboard (App) mounts only with a valid session; otherwise
 * the login view or the boot screen shows. Login is not a route, so the hash route (#/<project>/
 * <view>) survives signing in. Fixture mode has no session and renders the dashboard directly.
 *
 * The cloud's logged-out screens (router/publicRoutes.ts: sign-up, verify, resend) are routes:
 * they render here, outside the dashboard, while nobody is signed in on a cloud server (and,
 * with `meta.alsoSignedIn`, while someone is). Otherwise a signed-in browser, fixture mode and the
 * relay are sent from them to `/`.
 */
import { computed, onBeforeUnmount, onMounted, watch, watchEffect } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import App from './App.vue';
import { describeApiError } from './api/errors';
import AuthCard from './components/auth/AuthCard.vue';
import Icon from './components/Icon.vue';
import { useSession } from './composables/useApi';
import { welcomeText } from './domain/login';
import { linkSecretGeneration } from './router/linkSecrets';
import { isPublicRoute } from './router/publicRoutes';
import LoginView from './views/LoginView.vue';

/** How long the welcome confirmation stays up. */
const WELCOME_MS = 6000;

const session = useSession();
const route = useRoute();
const router = useRouter();
/** A new mailed link (even to the same route) starts its logged-out screen afresh. */
const linkGeneration = linkSecretGeneration(router);

const screen = computed<'app' | 'public' | 'login' | 'boot' | 'none'>(() => {
  const onPublic = isPublicRoute(route);
  const onCloud = session?.state.server?.kind === 'cloud';
  if (!session || session.state.phase === 'ready') {
    if (!onPublic) return 'app';
    return onCloud && route.meta.alsoSignedIn === true ? 'public' : 'none';
  }
  if (session.state.phase === 'login') return onPublic && onCloud ? 'public' : 'login';
  return 'boot';
});

// A logged-out screen that does not apply (signed in, fixture mode, relay) goes to `/`, where
// the dashboard picks the first project or the sign-in view shows.
watch(
  () => isPublicRoute(route) && (screen.value === 'none' || screen.value === 'login'),
  (leave) => {
    if (leave) void router.replace('/');
  },
  { immediate: true },
);

onMounted(() => {
  if (session?.state.phase === 'loading') void session.start();
});

watchEffect(() => {
  if (session && session.state.phase !== 'ready') document.title = 'ZeroAggro';
});

const welcome = computed(() => (session?.state.phase === 'ready' ? welcomeText(session.state.welcome) : null));
let welcomeTimer: ReturnType<typeof setTimeout> | null = null;
function clearWelcomeTimer() {
  if (welcomeTimer !== null) clearTimeout(welcomeTimer);
  welcomeTimer = null;
}
watch(welcome, (text) => {
  clearWelcomeTimer();
  if (text) welcomeTimer = setTimeout(() => session?.dismissWelcome(), WELCOME_MS);
});
onBeforeUnmount(clearWelcomeTimer);
</script>

<template>
  <App v-if="screen === 'app'" />
  <RouterView v-else-if="screen === 'public'" :key="linkGeneration" />
  <LoginView v-else-if="screen === 'login' && session" :session="session" />
  <!-- Through AuthCard: once /server named the cloud, its legal links show here too (#230). -->
  <AuthCard v-else-if="screen === 'boot' && session" testid="boot" :form="false">
    <p v-if="session.state.phase === 'loading'" class="login-sub" role="status">Connecting…</p>
    <template v-else>
      <h1>Can’t reach the server</h1>
      <p class="login-error" role="alert" data-testid="boot-error">{{ describeApiError(session.state.error) }}</p>
      <button type="button" class="btn primary login-submit" data-testid="boot-retry" @click="session.start()">Retry</button>
    </template>
  </AuthCard>
  <div v-if="welcome" class="toast" role="status" data-testid="welcome">
    <Icon name="check" size="sm" /><span>{{ welcome }}</span>
    <button type="button" class="icon-btn" aria-label="Dismiss" title="Dismiss" data-testid="welcome-dismiss" @click="session?.dismissWelcome()">
      <Icon name="x" size="sm" />
    </button>
  </div>
</template>
