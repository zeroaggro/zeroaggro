<script setup lang="ts">
/**
 * The person's page (cloud only, ApiCapabilities.account): profile, data export and account
 * deletion. Not a project view: project access lives in each project's Team & Settings.
 * Approved mockup: docs/mockups/zeroaggro-account.html, section d (D1/D2/C3). Where the cloud has
 * passkeys (#238, mockup docs/mockups/zeroaggro-passkeys.html D), a Passkeys card sits between
 * Profile and Password, and the Password card and the delete dialog adapt to the account's
 * factors (GET /me has_password and passkey_count).
 */
import { computed, nextTick, ref, useId } from 'vue';
import DeleteAccountDialog from '../components/account/DeleteAccountDialog.vue';
import Icon from '../components/Icon.vue';
import PasskeysCard from '../components/account/PasskeysCard.vue';
import PasswordCard from '../components/account/PasswordCard.vue';
import QueryError from '../components/QueryError.vue';
import { useAccountExport } from '../composables/useAccountExport';
import { useApiContext, useSession } from '../composables/useApi';
import { membershipCounts } from '../domain/account';
import { formatDate, toMs } from '../domain/format';
import { waitParts } from '../domain/password';
import { ownedPhrase, ownedQuota } from '../domain/projects';
import { useAccount } from '../queries';
import { useAppState } from '../state/appState';

const account = useAccount();
const session = useSession();
const { capabilities } = useApiContext();
const passkeysOn = computed(() => capabilities.passkeys);
const factors = computed(() => ({
  hasPassword: account.value.data?.user.has_password ?? true,
  passkeyCount: account.value.data?.passkey_count ?? 0,
}));
// A failure is shown by App.vue (session.state.logoutError).
const signOut = () => session?.logout().catch(() => {});

const user = computed(() => account.value.data?.user ?? null);
const counts = computed(() => (account.value.data ? membershipCounts(account.value.data) : null));
/** Null on a server from before project quotas: the memberships are counted then. */
const quota = computed(() => ownedQuota(account.value.data));
const { actions } = useAppState();
const limitId = useId();
const memberSince = computed(() => {
  const ms = toMs(user.value?.created_at);
  return ms === null ? null : formatDate(ms);
});

const exp = useAccountExport();
const expWait = computed(() => waitParts(exp.waitSec.value));

const deleteOpen = ref(false);
const deleteTrigger = ref<HTMLButtonElement | null>(null);
async function closeDelete() {
  deleteOpen.value = false;
  await nextTick();
  deleteTrigger.value?.focus();
}
</script>

<template>
  <div class="vh">
    <div class="vh-t">
      <h1>Account</h1>
      <p>Settings for you as a person. Project access lives in each project’s Team &amp; Settings.</p>
    </div>
    <button v-if="session" type="button" class="btn" data-testid="sign-out" @click="signOut"><Icon name="logout" />Sign out</button>
  </div>
  <QueryError v-if="account.error" title="Couldn’t load your account" :error="account.error" />
  <p v-else-if="!user || !counts" class="dim" role="status" data-testid="account-loading">Loading…</p>
  <div v-else class="acct" data-testid="account">
    <section class="card" data-testid="profile">
      <div class="card-h"><Icon name="user" /><h3>Profile</h3></div>
      <div class="card-b">
        <dl class="kv2">
          <dt>Email</dt>
          <dd>
            <b data-testid="account-email">{{ user.email }}</b>
            <span v-if="user.email_verified" class="badge on" data-testid="email-confirmed"><Icon name="check" />Confirmed</span>
            <span v-else class="badge warn" data-testid="email-unconfirmed"><Icon name="warn" />Unconfirmed</span>
          </dd>
          <dt>Projects</dt>
          <dd>
            <span data-testid="account-projects">
              <template v-if="quota">Owner of <b>{{ quota.owned }} of {{ quota.max }}</b> {{ quota.max === 1 ? 'project' : 'projects' }}<template v-if="quota.plan"> · <b>{{ quota.plan }}</b></template></template>
              <template v-else>Owner of <b>{{ counts.owner }}</b></template> · member of <b>{{ counts.member }}</b>
            </span>
            <span v-if="quota?.full" class="badge warn" data-testid="account-limit">Limit reached</span>
            <button
              type="button"
              class="btn sm"
              aria-haspopup="dialog"
              :disabled="!!quota?.full"
              :aria-describedby="quota?.full ? limitId : undefined"
              data-testid="account-new-project"
              @click="actions.openCreateProject()"
            >
              <Icon name="plus" size="sm" />New project
            </button>
            <p v-if="quota?.full" :id="limitId" class="guard-line limit-line" data-testid="account-limit-line">
              <Icon name="info" size="sm" />
              <span>
                You own {{ ownedPhrase(quota) }} your{{ quota.plan ? ` ${quota.plan}` : '' }} plan allows. Delete one you no longer use, or move to a larger plan, to create
                another. Projects you only joined don’t count.
              </span>
            </p>
          </dd>
          <template v-if="memberSince">
            <dt>Member since</dt>
            <dd data-testid="account-since">{{ memberSince }}</dd>
          </template>
        </dl>
      </div>
    </section>
    <PasskeysCard v-if="passkeysOn" :email="user.email" :has-password="factors.hasPassword" />
    <PasswordCard :factors="factors" :passkeys-on="passkeysOn" :passwordless-signup="capabilities.passwordlessSignup" :email="user.email" />
    <section class="card" data-testid="dsgvo">
      <div class="card-h"><Icon name="shield" /><h3>Your data (DSGVO)</h3></div>
      <div class="card-b">
        <p>Hosted in Germany and Finland. The dashboard loads no third-party fonts, scripts or trackers. Download everything we store about you as one JSON file:</p>
        <div class="export-what">
          <span><Icon name="user" />Profile and memberships</span>
          <span><Icon name="server" />Devices and sources of projects you own</span>
          <span><Icon name="issues" />Issues with their history</span>
          <span><Icon name="send" />Sinks, secrets removed</span>
          <span v-if="passkeysOn" data-testid="export-passkeys"><Icon name="passkey" />Passkey names and dates, never the keys</span>
        </div>
        <div class="set-acts">
          <button type="button" class="btn" :disabled="exp.disabled.value" data-testid="export" @click="exp.run"><Icon name="download" />Download my data</button>
          <span v-if="exp.phase.value === 'busy'" class="state-line" role="status" data-testid="export-busy"><span class="spin" aria-hidden="true"></span>Preparing your export…</span>
          <span v-else-if="exp.phase.value === 'done'" class="state-line ok" role="status" data-testid="export-done"><Icon name="check" />Downloaded <span class="mono">{{ exp.filename.value }}</span></span>
          <span v-else-if="exp.rateLimited.value" class="state-line err" data-testid="export-rate"><Icon name="clock" />You can download your data again in <b>{{ expWait.n }}</b> {{ expWait.unit }}.</span>
          <span v-else-if="exp.failure.value?.kind === 'failed'" class="state-line err" role="alert" data-testid="export-error"><Icon name="warn" />{{ exp.failure.value.message }}</span>
        </div>
        <p class="f-help">For projects you are only a member of, the file holds your membership, not the project’s data.</p>
      </div>
    </section>
    <section class="card danger" data-testid="delete-account">
      <div class="card-h"><Icon name="trash" /><h3>Delete account</h3></div>
      <div class="card-b">
        <p>Deletes your account, every project you own with everything in it, and your memberships elsewhere. This can’t be undone. Download your data first if you want to keep it.</p>
        <div class="set-acts">
          <button ref="deleteTrigger" type="button" class="btn danger" aria-haspopup="dialog" data-testid="delete" @click="deleteOpen = true"><Icon name="trash" />Delete account…</button>
        </div>
      </div>
    </section>
    <DeleteAccountDialog v-if="deleteOpen" :email="user.email" :factors="factors" :passkeys-on="passkeysOn" @close="closeDelete" />
  </div>
</template>

<style scoped>
.limit-line { flex-basis: 100%; margin-top: 0; }
</style>
