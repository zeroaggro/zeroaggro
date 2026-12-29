<script setup lang="ts">
/**
 * Add / edit a cloud sink (approved mockup docs/mockups/zeroaggro-sinks.html, the drawer): the type
 * picker (Built = the server's sink_types, the rest Planned and disabled), then one form for create
 * and edit. Relay sinks (Home Assistant, a target on a private address) open a read-only explainer
 * (RelaySinkExplainer) instead: Cloud never stores them. Payloads, checks and refusal texts are pure rules in domain/sinkForm.ts. Delete and
 * rotate are confirmed by the parent, whose dialogs sit above this drawer (`paused`).
 */
import { computed, nextTick, onBeforeUnmount, onMounted, onUpdated, ref, useId, watch } from 'vue';
import type { Issue, Severity, Sink, SinkTestResult, SinkWithSecret } from '../../api/types';
import { useApiContext } from '../../composables/useApi';
import { useModalFocus } from '../../composables/useModalFocus';
import { invalidateQueries } from '../../queries/cache';
import { formatDate, formatWhen, safeHttpUrl, toMs } from '../../domain/format';
import {
  addRecipients,
  describeSinkError,
  draftFromSink,
  type DrawerStart,
  EXPIRE_OPTIONS,
  isPushType,
  priorityOptions,
  randomTopic,
  RETRY_OPTIONS,
  secondsOptions,
  secretPreview,
  TOKEN_AGAIN,
  tokenAgain,
  type FieldKey,
  isKnownSeverity,
  MAX_RECIPIENTS,
  type MemberOption,
  newDraft,
  normalizeTag,
  PASSWORD_AGAIN,
  retryIn,
  routeTagError,
  sameConfig,
  secretMode,
  type SecretKey,
  type SinkDraft,
  type SinkFailure,
  smtpMoved,
  SMTP_PORTS,
  toCreateInput,
  toPatch,
  validateDraft,
} from '../../domain/sinkForm';
import {
  knownTags,
  MIN_SEVERITY_OPTIONS,
  type RelayExplainerTarget,
  outcomeInfo,
  pickerGroups,
  relayExplainerTarget,
  routingHint,
  ROTATE_AT_HOURS,
  SINK_TESTS_PER_HOUR,
  sinkDisplayName,
  statusBanner,
  TELEGRAM_DELETE_LIMIT_HOURS,
  testResultText,
  sinkTypeInfo,
} from '../../domain/sinks';
import Icon from '../Icon.vue';
import SevBadge from '../SevBadge.vue';
import RelaySinkExplainer from './RelaySinkExplainer.vue';
import SecretField from './SecretField.vue';

const props = defineProps<{
  start: DrawerStart;
  projectId: string;
  projectName: string;
  sinks: readonly Sink[];
  open: readonly Issue[];
  canEdit: boolean;
  /** Why the form is read-only (viewer, Cloud offline), or null. */
  readOnlyReason: string | null;
  readOnlyLabel: string;
  members: readonly MemberOption[];
  sinkTypes: readonly string[];
  now: number;
  /** A dialog of the parent is open above the drawer: it holds focus and Esc. */
  paused: boolean;
  /** The project's saved relay URL (none or unknown: null), for the relay explainer's link. */
  relayUrl?: string | null;
}>();
const emit = defineEmits<{ close: []; created: [result: SinkWithSecret]; saved: [sink: Sink]; delete: [sink: Sink]; rotate: [sink: Sink] }>();

const { sinks: api } = useApiContext();
const titleId = useId();
const panel = ref<HTMLElement | null>(null);
const body = ref<HTMLElement | null>(null);

const step = ref<'pick' | 'form' | 'relay'>(props.start.kind === 'add' ? 'pick' : 'form');
/** What the relay step explains; set when a relay card is picked. */
const relayTarget = ref<RelayExplainerTarget>('homeassistant');
const relayLink = computed(() => safeHttpUrl(props.relayUrl));
/**
 * The sink as of drawer open or the last save: what the draft started from, so the PATCH diff,
 * the checks and the secret modes compare against it. Null while creating.
 */
const base = ref<Sink | null>(props.start.kind === 'edit' ? props.start.sink : null);
/** The same sink as the list last refreshed it: shown (status, test target, masked secrets), never diffed. */
const live = computed(() => (base.value ? (props.sinks.find((s) => s.id === base.value!.id) ?? base.value) : null));
const draft = ref<SinkDraft>(base.value ? draftFromSink(base.value) : newDraft(''));
const baseline = ref(JSON.stringify(draft.value));
const showErrors = ref(false);
const serverError = ref<SinkFailure | null>(null);
const busy = ref<'save' | null>(null);
const created = ref(false);
type TestState = { state: 'run' } | { state: 'done'; result: SinkTestResult } | { state: 'failed'; failure: SinkFailure };
const test = ref<TestState | null>(null);
const testRetryAt = ref<number | null>(null);
const newTag = ref('');
const tagError = ref<string | null>(null);
const recipientInput = ref('');

const readOnly = computed(() => !props.canEdit);
const info = computed(() => sinkTypeInfo(draft.value.type));
const groups = computed(() => pickerGroups(props.sinkTypes));
const dirty = computed(() => JSON.stringify(draft.value) !== baseline.value);
const creating = computed(() => !base.value);

/** Someone changed the sink's settings since the draft started from `base`. */
const stale = computed(() => !!base.value && !!live.value && !sameConfig(live.value, base.value));
function rebase(s: Sink) {
  base.value = s;
  draft.value = draftFromSink(s);
  baseline.value = JSON.stringify(draft.value);
  showErrors.value = false;
}
/** Reload: the Reload button disappears with the note, so focus moves to the first field. */
function reload() {
  if (!live.value) return;
  rebase(live.value);
  void nextTick(() => body.value?.querySelector<HTMLElement>('input, select, button')?.focus());
}
// An untouched form follows the server silently; a dirty one keeps the user's draft until Reload.
watch(
  [stale, dirty],
  ([isStale, isDirty]) => {
    if (isStale && !isDirty && !busy.value && live.value) rebase(live.value);
  },
);
watch(
  draft,
  () => {
    serverError.value = null;
    if (dirty.value) test.value = null;
  },
  { deep: true },
);

const errors = computed(() => (showErrors.value ? validateDraft(draft.value, base.value) : {}));
function fieldError(k: FieldKey): string | undefined {
  return errors.value[k] ?? (serverError.value?.field === k ? serverError.value.text : undefined);
}
const formError = computed(() => (serverError.value && !serverError.value.field ? serverError.value.text : null));
const banner = computed(() => (live.value && !created.value ? statusBanner(live.value, props.open, props.now) : null));

/* ── Picker ── */

/** The picker card that opened the current step; Back returns focus to it. */
let pickedCard = '';

function pick(type: string) {
  pickedCard = `pick-${type}`;
  const me = props.members.find((m) => m.is_you);
  draft.value = newDraft(type, me ? [me.user_id] : []);
  baseline.value = JSON.stringify(draft.value);
  showErrors.value = false;
  step.value = 'form';
  void nextTick(() => body.value?.querySelector<HTMLElement>('input, select, button')?.focus());
}
/** A relay sink: Cloud stores nothing, so the drawer explains the relay config instead of a form. */
function openRelay(target: RelayExplainerTarget, card: string) {
  pickedCard = card;
  relayTarget.value = target;
  step.value = 'relay';
  void nextTick(() => body.value?.focus());
}
function back() {
  step.value = 'pick';
  serverError.value = null;
  focusTestId(pickedCard);
}

/* ── Fields ── */

const tags = computed(() => knownTags(props.sinks, props.open, draft.value.route_tags));
function toggleTag(t: string) {
  const d = draft.value;
  d.route_tags = d.route_tags.includes(t) ? d.route_tags.filter((x) => x !== t) : [...d.route_tags, t].sort();
}
function addTag() {
  const t = normalizeTag(newTag.value);
  tagError.value = null;
  if (!t) return;
  if (draft.value.route_tags.includes(t)) {
    newTag.value = '';
    return;
  }
  const err = routeTagError([...draft.value.route_tags, t]);
  if (err) {
    tagError.value = err;
    return;
  }
  draft.value.route_tags = [...draft.value.route_tags, t].sort();
  newTag.value = '';
}
function onTagKey(e: KeyboardEvent) {
  if (e.key === 'Enter' || e.key === ',') {
    e.preventDefault();
    addTag();
  }
}
const hint = computed(() => routingHint(draft.value, props.open, creating.value));
/** A stored threshold this build doesn't know: shown, kept, never picked again. */
const unknownSeverity = computed(() => (base.value && !isKnownSeverity(base.value.min_severity) ? (base.value.min_severity as string) : null));

function toggleMember(id: string) {
  const d = draft.value;
  d.members = d.members.includes(id) ? d.members.filter((x) => x !== id) : [...d.members, id];
}
/** Draft members that are no longer in the project: shown so they can be removed. */
const formerMembers = computed(() => draft.value.members.filter((id) => !props.members.some((m) => m.user_id === id)));

function commitRecipients() {
  if (!recipientInput.value.trim()) return;
  draft.value.to = addRecipients(draft.value.to, recipientInput.value);
  recipientInput.value = '';
}
function onRecipientKey(e: KeyboardEvent) {
  if (e.key === 'Enter' || e.key === ',' || e.key === ';') {
    e.preventDefault();
    commitRecipients();
  } else if (e.key === 'Backspace' && recipientInput.value === '' && draft.value.to.length) {
    draft.value.to = draft.value.to.slice(0, -1);
  }
}
function removeRecipient(i: number) {
  draft.value.to = draft.value.to.filter((_, j) => j !== i);
  focusTestId('f-to-input');
}

function mode(key: SecretKey) {
  return secretMode(draft.value, base.value, key);
}
function replace(key: SecretKey) {
  if (!draft.value.replacing.includes(key)) draft.value.replacing = [...draft.value.replacing, key];
  focusTestId(secretTestId(key));
}
function keep(key: SecretKey) {
  draft.value.replacing = draft.value.replacing.filter((k) => k !== key);
  draft.value[key] = '';
  focusTestId(`${secretTestId(key)}-replace`);
}
/** The `testid` of the secret's field in the template. */
const secretTestId = (key: SecretKey) => `f-${key.replace('_', '-')}`;
const telegramMasked = computed(() => live.value?.telegram?.bot_token ?? '');
const passwordAgain = computed(() => draft.value.type === 'email' && draft.value.transport === 'smtp' && mode('password') === 'set' && smtpMoved(draft.value, base.value) && !!draft.value.username.trim());
/** The masked preview of a stored secret, as the list last refreshed it. */
function masked(key: SecretKey) {
  return secretPreview(live.value, key);
}

/* ── Push sinks (ntfy, Gotify, Pushover) ── */

const pushType = computed(() => (isPushType(draft.value.type) ? draft.value.type : null));
/** Worst first, like the mockup's priority rows. */
const PRI_ROWS: readonly Severity[] = ['critical', 'warn', 'info'];
function genTopic() {
  draft.value.topic = randomTopic();
}
/** ntfy: remove the stored token on save; Keep current undoes it. */
function removeToken() {
  draft.value.clear_token = true;
  keep('token');
  focusTestId('f-token-undo');
}
function keepToken() {
  draft.value.clear_token = false;
  focusTestId('f-token-remove');
}
/** The clicked button unmounts with its branch; keep the keyboard user's place on its counterpart. */
function focusTestId(testid: string) {
  void nextTick(() => body.value?.querySelector<HTMLElement>(`[data-testid="${testid}"]`)?.focus());
}
const pushTokenAgain = computed(() => tokenAgain(draft.value, base.value));
const pushTokenKey = computed<SecretKey>(() => (draft.value.type === 'ntfy' ? 'token' : 'app_token'));
const transportSwitched = computed(() => !!base.value?.email && base.value.email.transport !== draft.value.transport);

/* ── Save ── */

async function focusFirstError() {
  await nextTick();
  const el = body.value?.querySelector<HTMLElement>('[aria-invalid="true"], .ferr');
  if (!el) return;
  el.scrollIntoView({ block: 'center' });
  if (el.matches('input, select')) el.focus();
}

async function submit() {
  // Enter in an unchanged saved form has nothing to send (the Save button is disabled too).
  if (readOnly.value || busy.value || (base.value && !dirty.value)) return;
  showErrors.value = true;
  if (Object.keys(validateDraft(draft.value, base.value)).length) {
    await focusFirstError();
    return;
  }
  busy.value = 'save';
  serverError.value = null;
  const was = base.value;
  try {
    if (!was) {
      const res = await api.createSink(props.projectId, toCreateInput(draft.value));
      rebase(res.sink);
      created.value = true;
      emit('created', res);
    } else {
      const saved = await api.updateSink(props.projectId, was.id, toPatch(draft.value, was, stale.value));
      rebase(saved);
      emit('saved', saved);
    }
    invalidateQueries();
  } catch (err) {
    serverError.value = describeSinkError(err, was ? 'save' : 'create', Date.now());
    if (serverError.value.field) await focusFirstError();
  } finally {
    busy.value = null;
  }
}

/* ── Test ── */

const testBlocked = computed(() => testRetryAt.value !== null && testRetryAt.value > props.now);
async function runTest() {
  const s = live.value;
  if (!s || dirty.value || test.value?.state === 'run' || testBlocked.value) return;
  test.value = { state: 'run' };
  try {
    test.value = { state: 'done', result: await api.testSink(props.projectId, s.id) };
    invalidateQueries();
  } catch (err) {
    const failure = describeSinkError(err, 'test', Date.now());
    if (failure.retryAt) testRetryAt.value = failure.retryAt;
    test.value = { state: 'failed', failure };
  }
}
const testView = computed(() => {
  const t = test.value;
  const s = live.value;
  if (!t || t.state === 'run' || !s) return null;
  if (t.state === 'failed') return { tone: 'warn', icon: 'clock' as const, title: 'Test not sent', text: t.failure.text };
  const k = t.result.result;
  const held = toMs(t.result.held_until);
  const o = outcomeInfo(k);
  return { tone: o.tone, icon: o.icon, title: o.title, text: testResultText(k, s, held !== null ? formatWhen(held, props.now, { today: false }) : null) };
});
const testHint = computed(() => {
  if (dirty.value) return 'Save your changes first: a test uses the saved settings.';
  if (testBlocked.value) return `Tests are paused; try again ${retryIn(testRetryAt.value!, props.now)}.`;
  return `Sends a short test to the saved target. Up to ${SINK_TESTS_PER_HOUR} tests per sink each hour.`;
});

/* ── Header ── */

const head = computed(() => {
  if (step.value === 'pick') return { icon: 'plus' as const, title: 'Add sink', sub: `Choose where ${props.projectName} sends its standing issues`, back: false };
  if (step.value === 'relay') {
    const ha = relayTarget.value === 'homeassistant';
    return { icon: ha ? sinkTypeInfo('homeassistant').icon : ('lan' as const), title: ha ? 'Home Assistant notifications' : 'A target on your network', sub: 'Runs on your relay, not in Cloud', back: true };
  }
  if (!live.value) return { icon: info.value.icon, title: `New ${info.value.label} sink`, sub: `${info.value.label} · delivered by Cloud · ${props.projectName}`, back: true };
  const s = live.value;
  const at = toMs(s.created_at);
  return { icon: info.value.icon, title: sinkDisplayName(s), sub: `${info.value.label}${at !== null ? ` · created ${formatDate(at)}` : ''} · ${s.id}`, back: false };
});

/* ── Drawer chrome ── */

// A re-render can remove the focused control without a better place to go (an unticked former
// member, a new tag switched off again). Stay in the drawer instead of dropping to <body>.
onUpdated(() => {
  if (!props.paused && document.activeElement === document.body) panel.value?.focus();
});

function close() {
  if (!busy.value) emit('close');
}
useModalFocus(panel, close, () => !props.paused);
let lastFocus: HTMLElement | null = null;
onMounted(() => {
  lastFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  document.body.style.overflow = 'hidden';
  panel.value?.querySelector<HTMLElement>('[data-testid="drawer-close"]')?.focus();
});
onBeforeUnmount(() => {
  document.body.style.overflow = '';
  lastFocus?.focus();
});

const segOn = (on: boolean) => ({ on });
</script>

<template>
  <div class="dr-scrim" @click="close" />
  <aside ref="panel" class="drawer" role="dialog" aria-modal="true" :aria-labelledby="titleId" tabindex="-1" data-testid="sink-drawer">
    <div class="dr-h">
      <button v-if="head.back" type="button" class="icon-btn" title="Back to sink types" aria-label="Back to sink types" data-testid="drawer-back" @click="back">
        <Icon name="back" />
      </button>
      <span class="s-ic"><Icon :name="head.icon" /></span>
      <div class="dr-t"><b :id="titleId">{{ head.title }}</b><span>{{ head.sub }}</span></div>
      <button type="button" class="icon-btn" title="Close (Esc)" aria-label="Close" data-testid="drawer-close" @click="close"><Icon name="x" /></button>
    </div>

    <!-- ── Type picker ── -->
    <div v-if="step === 'pick'" ref="body" class="dr-b" data-testid="sink-picker">
      <div class="pk-g">
        <div class="pk-gh">Built</div>
        <div class="pk-grid">
          <button v-for="t in groups.built" :key="t.type" type="button" class="pk" :data-testid="`pick-${t.type}`" @click="pick(t.type)">
            <span class="pk-top"><span class="s-ic"><Icon :name="t.icon" /></span><b>{{ t.label }}</b></span>
            <p>{{ t.blurb }}</p>
            <span class="caps"><span v-for="c in t.caps" :key="c.label" class="cap" :class="{ good: c.good }"><Icon :name="c.good ? 'check' : 'arrow'" />{{ c.label }}</span></span>
          </button>
        </div>
      </div>
      <div v-if="groups.planned.length" class="pk-g">
        <div class="pk-gh">Planned <span>· shown so you know what’s coming</span></div>
        <div class="pk-grid">
          <button
            v-for="t in groups.planned"
            :key="t.type"
            type="button"
            class="pk"
            :class="{ relay: t.relayOnly }"
            aria-disabled="true"
            title="Planned: not available yet"
            :data-testid="`pick-${t.type}`"
          >
            <span class="pk-top"><span class="s-ic"><Icon :name="t.icon" /></span><b>{{ t.label }}</b><span class="badge">Planned</span></span>
            <p>{{ t.blurb }}</p>
            <span class="caps">
              <span v-for="c in t.caps" :key="c.label" class="cap" :class="{ good: c.good }"><Icon :name="c.good ? 'check' : 'arrow'" />{{ c.label }}</span>
              <span v-if="t.relayOnly" class="cap relay"><Icon name="lan" />Relay only</span>
            </span>
          </button>
        </div>
      </div>
      <div class="pk-g">
        <div class="pk-gh">On your relay <span>· never stored in Cloud</span></div>
        <div class="pk-grid">
          <button v-for="t in groups.relay" :key="t.type" type="button" class="pk relay" :data-testid="`pick-${t.type}`" @click="openRelay(relayExplainerTarget(t.type), `pick-${t.type}`)">
            <span class="pk-top"><span class="s-ic"><Icon :name="t.icon" /></span><b>{{ t.label }}</b></span>
            <p>{{ t.blurb }}</p>
            <span class="caps">
              <span v-for="c in t.caps" :key="c.label" class="cap" :class="{ good: c.good }"><Icon :name="c.good ? 'check' : 'arrow'" />{{ c.label }}</span>
              <span class="cap relay"><Icon name="lan" />Relay only</span>
            </span>
          </button>
          <button type="button" class="pk relay" data-testid="pick-lan" @click="openRelay('lan', 'pick-lan')">
            <span class="pk-top"><span class="s-ic"><Icon name="lan" /></span><b>Something on your network</b></span>
            <p>Self-hosted ntfy, Gotify, a LAN webhook or mail server on a private address. Your relay delivers it.</p>
            <span class="caps"><span class="cap relay"><Icon name="lan" />Relay config</span></span>
          </button>
        </div>
      </div>
    </div>

    <!-- ── Relay explainer: read-only, no form ── -->
    <div v-else-if="step === 'relay'" ref="body" class="dr-b" tabindex="-1">
      <RelaySinkExplainer :target="relayTarget" :project-name="projectName" :relay-url="relayLink" />
    </div>

    <!-- ── Form ── -->
    <form v-else ref="body" class="dr-b" novalidate data-testid="sink-form" @submit.prevent="submit">
      <div v-if="readOnlyReason" class="note"><Icon name="lock" /><span>{{ readOnlyReason }}</span></div>
      <div v-if="created" class="note ok" role="status"><Icon name="check" /><span><b>Sink created.</b> Send a test to check it: tests use the saved settings.</span></div>
      <div v-if="stale && dirty && !busy" class="iwarn mb-4 items-center" role="status" data-testid="sink-stale">
        <Icon name="warn" /><span class="flex-1">This sink changed since you opened it. Saving sends only the fields you changed; Reload shows the current settings and drops your edits.</span>
        <button type="button" class="btn sm" data-testid="sink-reload" @click="reload"><Icon name="rotate" size="sm" />Reload</button>
      </div>
      <div v-if="banner" class="tres mb-4" :class="banner.tone" data-testid="sink-status-banner">
        <Icon :name="banner.icon" /><b>{{ banner.title }}</b>
        <p>{{ banner.text }}</p>
      </div>
      <div class="caps"><span v-for="c in info.caps" :key="c.label" class="cap" :class="{ good: c.good }"><Icon :name="c.good ? 'check' : 'arrow'" />{{ c.label }}</span></div>

      <section class="fs">
        <div class="fg">
          <div class="fl">
            <label for="f-name">Display name<i>optional</i></label>
            <input
              id="f-name"
              v-model="draft.name"
              class="in"
              :class="{ err: !!fieldError('name') }"
              :placeholder="draft.type === 'telegram' ? '#ops-alerts' : `e.g. ${info.label} · on-call`"
              autocomplete="off"
              spellcheck="false"
              :disabled="readOnly"
              :aria-invalid="fieldError('name') ? true : undefined"
              data-testid="f-name"
            />
            <p v-if="fieldError('name')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('name') }}</p>
          </div>
        </div>
      </section>

      <!-- Telegram -->
      <template v-if="draft.type === 'telegram'">
        <section class="fs">
          <div class="fs-h"><h3>Connection</h3><span>Telegram Bot API</span></div>
          <div class="fg">
            <SecretField
              v-model="draft.bot_token"
              label="Bot token"
              :mode="mode('bot_token')"
              :masked="telegramMasked"
              :error="fieldError('bot_token')"
              :readonly="readOnly"
              placeholder="123456789:AA…"
              hint="From @BotFather. Make the bot an admin of the chat so it can delete messages."
              testid="f-bot-token"
              @replace="replace('bot_token')"
              @keep="keep('bot_token')"
            />
            <div v-if="creating" class="fl">
              <label for="f-chat">Chat ID</label>
              <input
                id="f-chat"
                v-model="draft.chat_id"
                class="in mono"
                :class="{ err: !!fieldError('chat_id') }"
                placeholder="-1002184220913"
                inputmode="numeric"
                autocomplete="off"
                spellcheck="false"
                :disabled="readOnly"
                :aria-invalid="fieldError('chat_id') ? true : undefined"
                data-testid="f-chat-id"
              />
              <p v-if="fieldError('chat_id')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('chat_id') }}</p>
              <p class="hint">Numeric ID of the group or channel. The sink ID is <span class="mono">telegram:&lt;chat ID&gt;</span>, so it can’t change later.</p>
            </div>
            <div v-else class="fl">
              <span class="lb">Chat ID</span>
              <div class="in ro mono">{{ draft.chat_id }}</div>
              <p class="hint">Part of the sink ID, so it can’t change. For another chat, add a new sink.</p>
            </div>
          </div>
        </section>
        <section class="fs">
          <div class="fs-h"><h3>Behaviour</h3></div>
          <div class="fg">
            <div class="fl">
              <div class="tgl"><b>Auto-delete on resolve</b><span class="badge on col-start-2 row-span-2 row-start-1 self-center"><Icon name="check" />Always</span><p>The channel holds standing issues only — an empty channel means all green.</p></div>
              <div class="tgl">
                <b>{{ ROTATE_AT_HOURS }}h silent rotation</b><span class="badge on col-start-2 row-span-2 row-start-1 self-center"><Icon name="check" />Always</span>
                <p>Telegram refuses deletes after {{ TELEGRAM_DELETE_LIMIT_HOURS }}h, so long-standing messages are re-posted silently at {{ ROTATE_AT_HOURS }}h.</p>
              </div>
              <div class="tgl"><b>Loud on critical only</b><span class="badge on col-start-2 row-span-2 row-start-1 self-center"><Icon name="check" />Always</span><p>warn and info post silently and are edited in place; only an escalation to critical notifies again.</p></div>
            </div>
          </div>
        </section>
      </template>

      <!-- Email -->
      <template v-else-if="draft.type === 'email'">
        <section class="fs">
          <div class="fs-h"><h3>Delivery</h3></div>
          <div class="fg">
            <div class="fl">
              <span id="l-transport" class="lb">Send through</span>
              <div class="seg self-start" role="group" aria-labelledby="l-transport">
                <button type="button" :class="segOn(draft.transport === 'cloud')" :aria-pressed="draft.transport === 'cloud'" :disabled="readOnly" data-testid="transport-cloud" @click="draft.transport = 'cloud'">ZeroAggro mail</button>
                <button type="button" :class="segOn(draft.transport === 'smtp')" :aria-pressed="draft.transport === 'smtp'" :disabled="readOnly" data-testid="transport-smtp" @click="draft.transport = 'smtp'">Your SMTP server</button>
              </div>
              <p v-if="draft.transport === 'cloud'" class="hint">Sent by ZeroAggro’s mail server, only to members of this project with a verified address, so it can’t mail arbitrary addresses.</p>
              <p v-else class="hint">TLS is always on. Ports 25, 465, 587 and 2525.</p>
              <p v-if="transportSwitched" class="hint">Saving replaces the whole mail setup: the {{ base?.email?.transport === 'smtp' ? 'SMTP server settings are' : 'member list is' }} dropped.</p>
            </div>

            <div v-if="draft.transport === 'cloud'" class="fl">
              <span id="l-members" class="lb">Recipients<i>project members, up to {{ MAX_RECIPIENTS }}</i></span>
              <div class="mem" role="group" aria-labelledby="l-members" data-testid="f-members">
                <button
                  v-for="m in members"
                  :key="m.user_id"
                  type="button"
                  class="mem-i"
                  :class="{ dis: readOnly }"
                  role="checkbox"
                  :aria-checked="draft.members.includes(m.user_id)"
                  :aria-disabled="readOnly || undefined"
                  @click="!readOnly && toggleMember(m.user_id)"
                >
                  <span class="cbx"><Icon v-if="draft.members.includes(m.user_id)" name="check" /></span>
                  <span class="avatar">{{ m.name.charAt(0).toUpperCase() }}</span>
                  <span><b>{{ m.name }}<template v-if="m.is_you"> (you)</template></b><span>{{ m.sub }}</span></span>
                  <span />
                </button>
                <button
                  v-for="id in formerMembers"
                  :key="id"
                  type="button"
                  class="mem-i dis"
                  role="checkbox"
                  aria-checked="true"
                  :aria-disabled="readOnly || undefined"
                  @click="!readOnly && toggleMember(id)"
                >
                  <span class="cbx"><Icon name="check" /></span><span class="avatar">?</span>
                  <span><b class="mono">{{ id }}</b><span>not a member any more · gets no mail</span></span><span />
                </button>
                <p v-if="!members.length && !formerMembers.length" class="hint px-2.5 py-2">No members to list.</p>
              </div>
              <p v-if="fieldError('members')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('members') }}</p>
              <p class="hint">Each mail goes to the member’s current verified address. Someone who leaves the project stops getting mail.</p>
            </div>

            <template v-else>
              <div class="fl">
                <label for="f-rcp">Recipients<i>up to {{ MAX_RECIPIENTS }}</i></label>
                <div class="rcp" :class="{ err: !!fieldError('to') }" data-testid="f-to">
                  <span v-for="(a, i) in draft.to" :key="a" class="tag">
                    {{ a }}<button v-if="!readOnly" type="button" :aria-label="`Remove ${a}`" @click="removeRecipient(i)"><Icon name="x" size="sm" /></button>
                  </span>
                  <input
                    v-if="!readOnly && draft.to.length < MAX_RECIPIENTS"
                    id="f-rcp"
                    v-model="recipientInput"
                    :placeholder="draft.to.length ? 'add another' : 'name@example.com, then Enter'"
                    autocomplete="off"
                    spellcheck="false"
                    :aria-invalid="fieldError('to') ? true : undefined"
                    data-testid="f-to-input"
                    @keydown="onRecipientKey"
                    @blur="commitRecipients"
                  />
                </div>
                <p v-if="fieldError('to')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('to') }}</p>
              </div>
              <div class="fl half">
                <label for="f-host">SMTP host</label>
                <input id="f-host" v-model="draft.host" class="in mono" :class="{ err: !!fieldError('host') }" placeholder="smtp.example.com" autocomplete="off" spellcheck="false" :disabled="readOnly" :aria-invalid="fieldError('host') ? true : undefined" data-testid="f-host" />
                <p v-if="fieldError('host')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('host') }}</p>
              </div>
              <div class="fl half">
                <label for="f-port">Port</label>
                <select id="f-port" v-model.number="draft.port" class="in" :class="{ err: !!fieldError('port') }" :disabled="readOnly" :aria-invalid="fieldError('port') ? true : undefined" data-testid="f-port">
                  <option v-for="p in SMTP_PORTS" :key="p" :value="p">{{ p }}</option>
                </select>
                <p v-if="fieldError('port')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('port') }}</p>
              </div>
              <div class="fl">
                <span id="l-tls" class="lb">Encryption</span>
                <div class="seg self-start" role="group" aria-labelledby="l-tls">
                  <button type="button" :class="segOn(draft.tls === 'starttls')" :aria-pressed="draft.tls === 'starttls'" :disabled="readOnly" @click="draft.tls = 'starttls'">STARTTLS</button>
                  <button type="button" :class="segOn(draft.tls === 'tls')" :aria-pressed="draft.tls === 'tls'" :disabled="readOnly" @click="draft.tls = 'tls'">TLS</button>
                </div>
                <p v-if="fieldError('tls')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('tls') }}</p>
              </div>
              <div class="fl half">
                <label for="f-user">Username<i>optional</i></label>
                <input id="f-user" v-model="draft.username" class="in" :class="{ err: !!fieldError('username') }" placeholder="alerts@example.com" autocomplete="off" spellcheck="false" :disabled="readOnly" :aria-invalid="fieldError('username') ? true : undefined" data-testid="f-username" />
                <p v-if="fieldError('username')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('username') }}</p>
              </div>
              <div class="fl half" />
              <SecretField
                v-model="draft.password"
                label="Password"
                :mode="mode('password')"
                masked=""
                :error="fieldError('password')"
                :readonly="readOnly"
                optional
                hint="Needed with a username."
                testid="f-password"
                @replace="replace('password')"
                @keep="keep('password')"
              />
              <div v-if="passwordAgain && !fieldError('password')" class="fl">
                <div class="iwarn" data-testid="password-again"><Icon name="warn" /><span>{{ PASSWORD_AGAIN }}</span></div>
              </div>
              <div class="fl">
                <label for="f-from">From address</label>
                <input id="f-from" v-model="draft.from" class="in" :class="{ err: !!fieldError('from') }" placeholder="ZeroAggro <alerts@example.com>" autocomplete="off" spellcheck="false" :disabled="readOnly" :aria-invalid="fieldError('from') ? true : undefined" data-testid="f-from" />
                <p v-if="fieldError('from')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('from') }}</p>
              </div>
              <p class="hint fl">Mail server on your own network? Cloud only reaches public addresses; deliver it from your relay instead.</p>
            </template>
          </div>
        </section>
        <section class="fs">
          <div class="fs-h"><h3>Mails</h3></div>
          <div class="fg">
            <div class="fl">
              <span class="lb">What recipients get</span>
              <div class="thread">
                <div class="thread-h"><b>[{{ projectName }}] NAS /data at 84%</b><span>One thread per issue · fixed subject · plain text, no tracking</span></div>
                <ul>
                  <li><span class="sev sev-warn"><Icon name="warn" /><span>Warn</span></span><span>Opened — 6.72 TB of 8.0 TB used</span><span class="age">17:38</span></li>
                  <li><span class="sev sev-crit"><Icon name="crit" /><span>Critical</span></span><span>Re: escalated to critical — 95% used</span><span class="age">19:02</span></li>
                  <li><span class="ok-t"><Icon name="check" size="sm" />resolved</span><span>Re: resolved</span><span class="age">19:52</span></li>
                </ul>
              </div>
              <p class="hint">One mail per lifecycle event: opened, escalated, resolved. Updates that don’t escalate send nothing.</p>
            </div>
          </div>
        </section>
      </template>

      <!-- Webhook -->
      <template v-else-if="draft.type === 'webhook'">
        <section class="fs">
          <div class="fs-h"><h3>Endpoint</h3></div>
          <div class="fg">
            <div class="fl">
              <label for="f-url">URL</label>
              <input
                id="f-url"
                v-model="draft.url"
                class="in mono"
                :class="{ err: !!fieldError('url') }"
                placeholder="https://n8n.example.com/webhook/zeroaggro"
                inputmode="url"
                autocomplete="off"
                spellcheck="false"
                :disabled="readOnly"
                :aria-invalid="fieldError('url') ? true : undefined"
                data-testid="f-url"
              />
              <p v-if="fieldError('url')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('url') }}</p>
              <p class="hint">Public <span class="mono">https://</span> only. Redirects aren’t followed; timeout 10 s.</p>
            </div>
            <div class="fl">
              <span class="lb">Payload</span>
              <div class="in ro mono">schema_version 1 · JSON</div>
              <p class="hint"><span class="mono">docs/webhook-schema.md</span> describes it. A breaking change would be version 2.</p>
            </div>
            <div class="fl">
              <span class="lb">Signing secret</span>
              <div class="sec">
                <span v-if="creating" class="sec-v"><Icon name="key" />Generated when you create the sink and shown once</span>
                <template v-else>
                  <span class="sec-v"><Icon name="lock" />set<template v-if="live?.webhook?.secret"> · <span class="mono">{{ live.webhook.secret }}</span></template></span>
                  <button v-if="!readOnly" type="button" class="btn sm" data-testid="rotate-secret" @click="live && emit('rotate', live)"><Icon name="rotate" size="sm" />Rotate</button>
                </template>
              </div>
              <p v-if="!creating" class="hint">Shown only once, when created or rotated. Rotating takes effect at once; there is no grace window.</p>
            </div>
            <p class="hint fl">Receiver on your own network? Cloud only reaches public addresses; deliver it from your relay instead.</p>
          </div>
        </section>
        <section class="fs">
          <div class="fs-h"><h3>Verify on your side</h3><span>every request</span></div>
          <div class="fg">
            <div class="fl">
              <pre class="code"><span class="k">POST</span> <span class="v">/webhook/zeroaggro</span>
<span class="k">User-Agent:</span> <span class="v">ZeroAggro-Webhook/1</span>
<span class="k">X-ZeroAggro-Event:</span> <span class="v">issue.escalated</span>
<span class="k">X-ZeroAggro-Delivery:</span> <span class="v">dlv_01JF6Q8Z3K9M2V</span>
<span class="k">X-ZeroAggro-Signature:</span> <span class="v">t=1765482120,v1=5f1c9a…e04b</span>

<span class="k">{</span> <span class="k">"schema_version":</span> <span class="v">1</span>, <span class="k">"event":</span> <span class="v">"issue.escalated"</span>, <span class="k">"issue":</span> <span class="v">{ … }</span> <span class="k">}</span></pre>
              <p class="hint">
                Compute HMAC-SHA256 of <span class="mono">"&lt;t&gt;." + raw body</span> with the secret, compare it to <span class="mono">v1</span> in constant time, and reject when
                <span class="mono">t</span> is more than 5 minutes off. Events: <span class="mono">issue.opened</span>, <span class="mono">issue.updated</span>,
                <span class="mono">issue.escalated</span>, <span class="mono">issue.resolved</span>, <span class="mono">sink.test</span>.
              </p>
            </div>
          </div>
        </section>
      </template>

      <!-- ntfy -->
      <template v-else-if="draft.type === 'ntfy'">
        <section class="fs">
          <div class="fs-h"><h3>Connection</h3></div>
          <div class="fg">
            <div class="fl">
              <label for="f-server">Server</label>
              <input id="f-server" v-model="draft.server_url" class="in mono" :class="{ err: !!fieldError('server_url') }" placeholder="https://ntfy.sh" inputmode="url" autocomplete="off" spellcheck="false" :disabled="readOnly" :aria-invalid="fieldError('server_url') ? true : undefined" data-testid="f-server-url" />
              <p v-if="fieldError('server_url')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('server_url') }}</p>
            </div>
            <div class="fl">
              <label for="f-topic">Topic</label>
              <div class="in-row">
                <input id="f-topic" v-model="draft.topic" class="in mono" :class="{ err: !!fieldError('topic') }" placeholder="za-…" autocomplete="off" spellcheck="false" :disabled="readOnly" :aria-invalid="fieldError('topic') ? true : undefined" data-testid="f-topic" />
                <button v-if="!readOnly" type="button" class="btn sm h-[34px]" data-testid="f-topic-random" @click="genTopic"><Icon name="rotate" size="sm" />Random</button>
              </div>
              <p v-if="fieldError('topic')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('topic') }}</p>
              <p class="hint">Anyone who knows a topic on ntfy.sh can read it. Use a long random topic, an access token, or both.</p>
            </div>
            <div v-if="draft.clear_token" class="fl">
              <span class="lb">Access token</span>
              <div class="sec" data-testid="f-token-removed">
                <span class="sec-v"><Icon name="trash" />removed when you save</span>
                <button type="button" class="btn sm ghost" data-testid="f-token-undo" @click="keepToken">Keep current</button>
              </div>
            </div>
            <SecretField
              v-else
              v-model="draft.token"
              label="Access token"
              :mode="mode('token')"
              :masked="masked('token')"
              :error="fieldError('token')"
              :readonly="readOnly"
              optional
              removable
              placeholder="tk_…"
              testid="f-token"
              @replace="replace('token')"
              @keep="keep('token')"
              @remove="removeToken"
            />
            <div v-if="pushTokenAgain && !fieldError(pushTokenKey)" class="fl">
              <div class="iwarn" data-testid="token-again"><Icon name="warn" /><span>{{ TOKEN_AGAIN }}</span></div>
            </div>
            <p class="hint fl">ntfy server on your own network? Cloud only reaches public addresses; deliver it from your relay instead.</p>
          </div>
        </section>
      </template>

      <!-- Gotify -->
      <template v-else-if="draft.type === 'gotify'">
        <section class="fs">
          <div class="fs-h"><h3>Connection</h3></div>
          <div class="fg">
            <div class="fl">
              <label for="f-server">Server</label>
              <input id="f-server" v-model="draft.server_url" class="in mono" :class="{ err: !!fieldError('server_url') }" placeholder="https://gotify.example.com" inputmode="url" autocomplete="off" spellcheck="false" :disabled="readOnly" :aria-invalid="fieldError('server_url') ? true : undefined" data-testid="f-server-url" />
              <p v-if="fieldError('server_url')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('server_url') }}</p>
            </div>
            <SecretField
              v-model="draft.app_token"
              label="App token"
              :mode="mode('app_token')"
              :masked="masked('app_token')"
              :error="fieldError('app_token')"
              :readonly="readOnly"
              placeholder="A…"
              hint="Create an application in Gotify and paste its token."
              testid="f-app-token"
              @replace="replace('app_token')"
              @keep="keep('app_token')"
            />
            <div v-if="pushTokenAgain && !fieldError(pushTokenKey)" class="fl">
              <div class="iwarn" data-testid="token-again"><Icon name="warn" /><span>{{ TOKEN_AGAIN }}</span></div>
            </div>
            <p class="hint fl">Gotify server on your own network? Cloud only reaches public addresses; deliver it from your relay instead.</p>
          </div>
        </section>
      </template>

      <!-- Pushover -->
      <template v-else-if="draft.type === 'pushover'">
        <section class="fs">
          <div class="fs-h"><h3>Connection</h3><span>api.pushover.net</span></div>
          <div class="fg">
            <SecretField
              v-model="draft.user_key"
              label="User key"
              :mode="mode('user_key')"
              :masked="masked('user_key')"
              :error="fieldError('user_key')"
              :readonly="readOnly"
              placeholder="u…"
              testid="f-user-key"
              @replace="replace('user_key')"
              @keep="keep('user_key')"
            />
            <SecretField
              v-model="draft.api_token"
              label="API token"
              :mode="mode('api_token')"
              :masked="masked('api_token')"
              :error="fieldError('api_token')"
              :readonly="readOnly"
              placeholder="a…"
              hint="From an application you create in Pushover."
              testid="f-api-token"
              @replace="replace('api_token')"
              @keep="keep('api_token')"
            />
            <div class="fl">
              <label for="f-device">Device<i>optional</i></label>
              <input id="f-device" v-model="draft.device" class="in mono" :class="{ err: !!fieldError('device') }" placeholder="all devices" autocomplete="off" spellcheck="false" :disabled="readOnly" :aria-invalid="fieldError('device') ? true : undefined" data-testid="f-device" />
              <p v-if="fieldError('device')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('device') }}</p>
            </div>
          </div>
        </section>
      </template>

      <!-- Push priorities (ntfy, Gotify, Pushover) -->
      <section v-if="pushType" class="fs" data-testid="f-priority-section">
        <div class="fs-h"><h3>Priority</h3><span>per severity</span></div>
        <div class="fg">
          <div class="fl">
            <span class="lb">{{ info.label }} priority</span>
            <div class="pri" data-testid="f-priorities">
              <label v-for="sv in PRI_ROWS" :key="sv">
                <SevBadge :severity="sv" />
                <select v-model.number="draft.priorities[sv]" class="in" :class="{ err: !!fieldError('priorities') }" :disabled="readOnly" :aria-label="`${info.label} priority for ${sv}`" :data-testid="`f-pri-${sv}`">
                  <option v-for="o in priorityOptions(pushType, draft.priorities[sv])" :key="o.value" :value="o.value">{{ o.label }}</option>
                </select>
              </label>
            </div>
            <p v-if="fieldError('priorities')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('priorities') }}</p>
            <p v-if="pushType === 'gotify'" class="hint">Gotify can’t delete a message with an app token, so resolve sends a short “resolved” notice.</p>
          </div>
          <div v-if="pushType === 'pushover'" class="fl">
            <div class="tgl">
              <b>Emergency priority for critical</b>
              <button
                type="button"
                class="tsw"
                role="switch"
                :aria-checked="draft.emergency"
                :aria-disabled="readOnly || undefined"
                aria-label="Emergency priority for critical"
                data-testid="f-emergency"
                @click="!readOnly && (draft.emergency = !draft.emergency)"
              >
                <span class="sw" /><span class="tsw-l">{{ draft.emergency ? 'On' : 'Off' }}</span>
              </button>
              <p>Repeats the alert until someone acknowledges it in the app. Only critical issues, never warn or info.</p>
              <div v-if="draft.emergency" class="fg sub">
                <div class="fl half">
                  <label for="f-em-retry">Repeat every</label>
                  <select id="f-em-retry" v-model.number="draft.retry_sec" class="in" :disabled="readOnly" data-testid="f-em-retry">
                    <option v-for="o in secondsOptions(RETRY_OPTIONS, draft.retry_sec)" :key="o.value" :value="o.value">{{ o.label }}</option>
                  </select>
                </div>
                <div class="fl half">
                  <label for="f-em-expire">Give up after</label>
                  <select id="f-em-expire" v-model.number="draft.expire_sec" class="in" :disabled="readOnly" data-testid="f-em-expire">
                    <option v-for="o in secondsOptions(EXPIRE_OPTIONS, draft.expire_sec)" :key="o.value" :value="o.value">{{ o.label }}</option>
                  </select>
                </div>
              </div>
            </div>
            <p v-if="fieldError('emergency')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('emergency') }}</p>
          </div>
        </div>
      </section>

      <!-- Routing -->
      <section class="fs">
        <div class="fs-h"><h3>Routing</h3><span>which issues it gets</span></div>
        <div class="fg">
          <div class="fl">
            <span id="l-tags" class="lb">Route tags</span>
            <div class="chips" role="group" aria-labelledby="l-tags" data-testid="f-tags">
              <button v-for="t in tags" :key="t" type="button" class="chip" :aria-pressed="draft.route_tags.includes(t)" :disabled="readOnly" @click="toggleTag(t)">
                <Icon v-if="draft.route_tags.includes(t)" name="check" />{{ t }}
              </button>
              <input
                v-if="!readOnly"
                v-model="newTag"
                class="in chip-in"
                placeholder="+ new tag"
                aria-label="New route tag"
                autocomplete="off"
                spellcheck="false"
                data-testid="f-new-tag"
                @keydown="onTagKey"
                @blur="addTag"
              />
            </div>
            <p v-if="tagError || fieldError('route_tags')" class="ferr"><Icon name="crit" size="sm" />{{ tagError || fieldError('route_tags') }}</p>
            <p class="hint" data-testid="routing-hint">{{ hint }}</p>
          </div>
          <div class="fl">
            <span id="l-min" class="lb">Minimum severity</span>
            <div class="seg self-start flex-wrap" role="group" aria-labelledby="l-min" data-testid="f-min-severity">
              <button
                v-for="o in MIN_SEVERITY_OPTIONS"
                :key="o.value"
                type="button"
                :class="segOn(draft.min_severity === o.value)"
                :aria-pressed="draft.min_severity === o.value"
                :disabled="readOnly"
                @click="draft.min_severity = o.value"
              >
                {{ o.label }}
              </button>
              <button
                v-if="unknownSeverity"
                type="button"
                :class="segOn(draft.min_severity === unknownSeverity)"
                :aria-pressed="draft.min_severity === unknownSeverity"
                disabled
                title="Stored by a newer server; kept unless you pick another"
                data-testid="f-min-severity-unknown"
              >
                {{ unknownSeverity }}
              </button>
            </div>
            <p v-if="fieldError('min_severity')" class="ferr"><Icon name="crit" size="sm" />{{ fieldError('min_severity') }}</p>
            <p class="hint">Issues below it never reach this sink. One that escalates to this level is posted at that moment.</p>
          </div>
        </div>
      </section>
      <button type="submit" hidden />
    </form>

    <!-- ── Footer ── Save and Send test use aria-disabled: a focused button that turns `disabled` loses focus. -->
    <div class="dr-f">
      <template v-if="step === 'pick'">
        <div class="dr-f-row"><span class="spacer" /><button type="button" class="btn" @click="close">Cancel</button></div>
      </template>
      <template v-else-if="step === 'relay'">
        <div class="dr-f-row">
          <button type="button" class="btn ghost" data-testid="relay-back" @click="back"><Icon name="back" />Back</button>
          <span class="spacer" />
          <a v-if="relayLink" class="btn primary" :href="relayLink" data-testid="relay-open"><Icon name="lan" />Open relay dashboard</a>
          <button v-else type="button" class="btn" data-testid="relay-close" @click="close">Close</button>
        </div>
      </template>
      <template v-else-if="readOnly">
        <div class="dr-f-row"><span class="hint">{{ readOnlyLabel }}</span><span class="spacer" /><button type="button" class="btn" @click="close">Close</button></div>
      </template>
      <template v-else>
        <template v-if="live">
          <div class="test">
            <button type="button" class="btn" :aria-disabled="dirty || test?.state === 'run' || testBlocked || undefined" data-testid="sink-test" @click="runTest">
              <span v-if="test?.state === 'run'" class="spin" aria-hidden="true" /><Icon v-else name="zap" />Send test
            </button>
            <span class="hint">{{ testHint }}</span>
          </div>
          <div v-if="test?.state === 'run'" class="tres run" role="status"><span class="spin" aria-hidden="true" /><b>Sending test…</b></div>
          <div v-else-if="testView" class="tres" :class="testView.tone" role="status" data-testid="sink-test-result">
            <Icon :name="testView.icon" /><b>{{ testView.title }}</b>
            <p>{{ testView.text }}</p>
          </div>
        </template>
        <p v-if="formError" class="ferr" role="alert" data-testid="sink-form-error"><Icon name="crit" size="sm" />{{ formError }}</p>
        <div class="dr-f-row">
          <button v-if="live" type="button" class="btn ghost danger" data-testid="drawer-delete" @click="emit('delete', live)"><Icon name="trash" />Delete</button>
          <span class="spacer" />
          <button type="button" class="btn" :disabled="!!busy" @click="close">{{ base && !dirty ? 'Close' : 'Cancel' }}</button>
          <button type="button" class="btn primary" :aria-disabled="!!busy || (!!base && !dirty) || undefined" data-testid="sink-save" @click="submit">
            <span v-if="busy" class="spin" aria-hidden="true" /><Icon v-else-if="!base" name="plus" />{{ base ? 'Save changes' : 'Create sink' }}
          </button>
        </div>
      </template>
    </div>
  </aside>
</template>
