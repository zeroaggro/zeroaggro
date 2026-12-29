<script setup lang="ts">
/**
 * Recover the account from the mailed link (mockup C2; with passkeys mockup A4), routed at
 * `/reset-password` (router/publicRoutes.ts), also while signed in. The link is
 * `<PUBLIC_URL>/#/reset-password?token=za_r_…`: the token sits in the URL fragment, which the
 * browser never sends to a server. It is read once, kept in this component's memory only, and
 * removed from the address and the history entry.
 *
 * A new password ends every session, this browser's included, so there is no auto-login: the
 * session shows sign-in with the `password_reset` notice (a signed-in tab drops to it).
 *
 * Where the cloud has passkeys (#238) the link can instead create a new passkey, optionally
 * revoking every older one (a lost or stolen authenticator). That also ends every session, then
 * signs this browser in with the new passkey (ADR 0016): the dashboard opens with a welcome.
 * Every refused token is one "This link no longer works" screen, with a way to a new link.
 */
import { computed, nextTick, ref } from 'vue';
import { useRouter } from 'vue-router';
import AuthCard from '../components/auth/AuthCard.vue';
import PasskeyLabelField from '../components/auth/PasskeyLabelField.vue';
import PasskeyNotice from '../components/auth/PasskeyNotice.vue';
import Icon from '../components/Icon.vue';
import AuthNotice from '../components/account/AuthNotice.vue';
import FormAlert from '../components/account/FormAlert.vue';
import PasswordField from '../components/account/PasswordField.vue';
import { useApiContext, useSession } from '../composables/useApi';
import { useCeremony } from '../composables/useCeremony';
import { useCountdown } from '../composables/useCountdown';
import { useLinkToken } from '../composables/useLinkToken';
import { useSpentLink } from '../composables/useSpentLink';
import { maskToken } from '../domain/accountForms';
import { passkeyLabelProblem, PASSKEYS_UNSUPPORTED } from '../domain/passkeys';
import { PASSWORD_HELP, backLabel, describePasswordError, newPasswordProblem, type PasswordFailure } from '../domain/password';
import { PUBLIC_ROUTE } from '../router/publicRoutes';

type RecoverTab = 'passkey' | 'password';

const ctx = useApiContext();
const session = useSession();
const router = useRouter();
const token = useLinkToken();
const spentLink = useSpentLink();
const backText = computed(() => backLabel(session?.state.phase === 'ready'));

const passkeysOn = ctx.capabilities.passkeys;
const passkeyReady = ctx.passkeys.supported();
const tab = ref<RecoverTab>(passkeysOn && passkeyReady ? 'passkey' : 'password');

const password = ref('');
const busy = ref(false);
const done = ref(false);
const failure = ref<PasswordFailure | null>(token ? null : { kind: 'invalid_link' });
const { seconds: waitSec, start: startWait } = useCountdown(ctx.now);

const label = ref('');
const labelError = ref<string | null>(null);
const revokeExisting = ref(false);
const ceremony = useCeremony();

const invalidLink = computed(() => failure.value?.kind === 'invalid_link' || ceremony.failure.value?.link === 'new_reset_link');
const fieldError = computed(() => (failure.value?.kind === 'field' ? failure.value.message : null));
const formError = computed(() => (failure.value?.kind === 'form' ? failure.value.message : null));
const blocked = computed(() => busy.value || done.value || waitSec.value > 0);
const working = computed(() => busy.value || ceremony.busy.value);

function selectTab(to: RecoverTab) {
  if (ceremony.busy.value || busy.value) return;
  tab.value = to;
}

/** Arrow keys move between the two tabs (WAI-ARIA tabs pattern). */
async function onTabKey(e: KeyboardEvent) {
  if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
  e.preventDefault();
  const list = e.currentTarget as HTMLElement;
  selectTab(tab.value === 'passkey' ? 'password' : 'passkey');
  // Focus follows the selection once the DOM shows it.
  await nextTick();
  list.querySelector<HTMLElement>('[aria-selected="true"]')?.focus();
}

async function submit() {
  if (tab.value === 'passkey') await createPasskey();
  else await savePassword();
}

async function createPasskey() {
  if (!token || done.value || !passkeyReady) return;
  labelError.value = passkeyLabelProblem(label.value, false);
  if (labelError.value) return;
  const revoke = revokeExisting.value;
  const ok = await ceremony.run('recover', (signal) => ctx.passkeys.recover(token, { revokeExisting: revoke, label: label.value }, signal), {
    evenIfLeft: true,
  });
  if (!ok) return;
  // The link is spent: every session ended and the server signed this browser in with the new
  // passkey. Never back to the form, even if /me fails now.
  done.value = true;
  ctx.session?.credentialsRotated();
  await spentLink.enter(revoke ? 'passkey_recovered_revoked' : 'passkey_recovered', 'always');
}

async function savePassword() {
  if (blocked.value || !token) return;
  const problem = newPasswordProblem(password.value);
  if (problem) {
    failure.value = { kind: 'field', field: 'new_password', message: problem };
    return;
  }
  busy.value = true;
  failure.value = null;
  try {
    await ctx.auth.resetPassword(token, password.value);
    password.value = '';
    done.value = true;
    // Every session ended: a signed-in tab drops to sign-in with the notice.
    session?.showSignIn('password_reset');
    spentLink.home();
  } catch (err) {
    const f = describePasswordError('reset', err, ctx.now());
    failure.value = f;
    startWait(f.kind === 'form' ? f.retryAt : null);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <AuthCard v-if="invalidLink" testid="reset-password" :form="false">
    <AuthNotice icon="warn" tone="crit" title="This link no longer works" data-testid="reset-invalid">
      <p v-if="passkeysOn">It may have expired, or it was already used. Recovery links work once, for one hour.</p>
      <p v-else>It may have expired, or it was already used. Reset links work once, for a short time.</p>
      <template #links>
        <button type="button" data-testid="reset-new-link" @click="router.push({ name: PUBLIC_ROUTE.forgotPassword })">Request a new link</button>
        <button type="button" data-testid="reset-back" @click="router.push('/')">{{ backText }}</button>
      </template>
    </AuthNotice>
  </AuthCard>

  <AuthCard v-else-if="passkeysOn" testid="reset-password" :busy="working" novalidate @submit="submit">
    <h1>Recover your account</h1>
    <p class="login-sub"><Icon name="key" size="sm" /><span>Recovery link from your mail</span></p>
    <div v-if="token" class="tok" data-testid="reset-link-token">
      <Icon name="check" size="sm" /><span>Token from your link <code>{{ maskToken(token) }}</code></span>
    </div>
    <div class="seg full" role="tablist" aria-label="How to recover" @keydown="onTabKey">
      <button
        id="reset-tab-passkey"
        type="button"
        role="tab"
        :aria-selected="tab === 'passkey'"
        aria-controls="reset-panel"
        :tabindex="tab === 'passkey' ? 0 : -1"
        :class="{ on: tab === 'passkey' }"
        :disabled="working"
        data-testid="reset-tab-passkey"
        @click="selectTab('passkey')"
      >
        <Icon name="passkey" size="sm" />New passkey
      </button>
      <button
        id="reset-tab-password"
        type="button"
        role="tab"
        :aria-selected="tab === 'password'"
        aria-controls="reset-panel"
        :tabindex="tab === 'password' ? 0 : -1"
        :class="{ on: tab === 'password' }"
        :disabled="working"
        data-testid="reset-tab-password"
        @click="selectTab('password')"
      >
        <Icon name="key" size="sm" />New password
      </button>
    </div>

    <div id="reset-panel" class="reset-panel" role="tabpanel" :aria-labelledby="`reset-tab-${tab}`">
      <template v-if="tab === 'passkey'">
        <h2 class="tab-h">Create a new passkey</h2>
        <div v-if="!passkeyReady" class="neutral-note" data-testid="reset-passkey-unsupported">
          <Icon name="info" size="sm" /><span>{{ PASSKEYS_UNSUPPORTED }} Or set a new password instead.</span>
        </div>
        <PasskeyLabelField v-model="label" testid="reset-label" :error="labelError" :disabled="ceremony.busy.value" @edit="labelError = null" />
        <label class="chk">
          <input v-model="revokeExisting" type="checkbox" name="revoke" :disabled="ceremony.busy.value" data-testid="reset-revoke" />
          <span>
            <b>Revoke all existing passkeys</b>
            <span class="d">
              Tick this if a device or security key was lost or stolen: every passkey you enrolled before stops working. Left unticked, your
              existing passkeys keep working.
            </span>
          </span>
        </label>
        <div v-if="revokeExisting" class="warn-note" data-testid="reset-revoke-warning">
          <Icon name="warn" size="sm" />
          <span>
            <b>Only the new passkey will work.</b> Finishing also signs you out on <b>every other device</b>; this browser stays signed in
            with the new passkey.
          </span>
        </div>
        <p v-else class="login-note">
          Finishing signs you out on <b>every other device</b>; this browser stays signed in with the new passkey.
        </p>
        <PasskeyNotice v-if="ceremony.failure.value" :failure="ceremony.failure.value" :wait-seconds="ceremony.wait.seconds.value" testid="reset-error" />
        <button
          type="submit"
          class="btn primary login-submit"
          :disabled="ceremony.busy.value || ceremony.wait.seconds.value > 0 || done || !passkeyReady"
          data-testid="reset-submit"
        >
          <template v-if="ceremony.busy.value"><span class="spin" aria-hidden="true"></span>Waiting for your passkey…</template>
          <template v-else><Icon name="passkey" />{{ revokeExisting ? 'Create passkey and revoke the others' : 'Create passkey' }}</template>
        </button>
      </template>

      <template v-else>
        <h2 class="tab-h">Set a new password</h2>
        <PasswordField
          v-model="password"
          label="New password"
          autocomplete="new-password"
          :error="fieldError"
          :help="PASSWORD_HELP"
          testid="reset-password-input"
        />
        <p class="login-note">
          Saving signs you out on <b>every device</b>, this browser included. Your passkeys keep working; revoke a lost one in Account
          afterwards.
        </p>
        <FormAlert v-if="formError" :message="formError" :wait-seconds="waitSec" testid="reset-error" />
        <button type="submit" class="btn primary login-submit" :disabled="blocked" data-testid="reset-submit">
          {{ busy ? 'Saving…' : 'Save new password' }}
        </button>
      </template>
    </div>
  </AuthCard>

  <AuthCard v-else testid="reset-password" :busy="busy" novalidate @submit="submit">
    <h1>Set a new password</h1>
    <p class="login-sub"><Icon name="key" size="sm" /><span>Reset link from your mail</span></p>

    <PasswordField
      v-model="password"
      label="New password"
      autocomplete="new-password"
      :error="fieldError"
      :help="PASSWORD_HELP"
      testid="reset-password-input"
    />
    <p class="login-note">Saving signs you out on <b>every device</b>, this browser included.</p>

    <FormAlert v-if="formError" :message="formError" :wait-seconds="waitSec" testid="reset-error" />

    <button type="submit" class="btn primary login-submit" :disabled="blocked" data-testid="reset-submit">
      {{ busy ? 'Saving…' : 'Save new password' }}
    </button>
  </AuthCard>
</template>

<style scoped>
.login-note b { color: var(--fg); font-weight: 600; }
.reset-panel { display: flex; flex-direction: column; gap: 14px; }
</style>
