/**
 * The add/edit sink form as pure rules (ADR 0011; approved mockup docs/mockups/zeroaggro-sinks.html):
 * the draft a form edits, what it checks before sending, the exact POST and PATCH bodies, and
 * what a refused request says and next to which field.
 *
 * Payload rules the cloud depends on:
 *  - min_severity is always sent, as info, warn or critical (the PATCH refuses ""). A stored value
 *    this build doesn't know (a newer server's) is kept as it is and left out of the PATCH until the
 *    user picks a known one.
 *  - A write-only secret (Telegram bot token, SMTP password) is sent only when the user typed a
 *    new one; an omitted secret is kept.
 *  - A stored SMTP password must be sent again when host, port or username changes
 *    (cloud/internal/store/sink_email.go), so the form asks for it before sending. The same holds
 *    for a stored ntfy or Gotify token when the server URL changes (#145).
 *  - ntfy's optional token is removed with `clear_token: true`; Pushover's emergency priority is
 *    turned off with `emergency: null`.
 */
import { ApiError } from '../api/errors';
import type { EmailTransport, NewSinkInput, PushoverEmergency, Severity, Sink, SinkPatch, SinkPriorities, SmtpInput, SmtpTls } from '../api/types';
import { describeRequestFailure } from './login';
import { looksLikeEmail, normalizeEmail } from './team';

/** mail.MaxRecipients: members (transport cloud) or addresses (transport smtp). */
export const MAX_RECIPIENTS = 10;
/** protocol.MaxRouteTags and MaxRouteTagLen. */
export const MAX_ROUTE_TAGS = 8;
export const MAX_ROUTE_TAG_LEN = 32;
export const MAX_NAME_CHARS = 100;
/** The SMTP ports both tiers accept. */
export const SMTP_PORTS: readonly number[] = [587, 465, 2525, 25];
export const SEVERITIES: readonly Severity[] = ['info', 'warn', 'critical'];

export type SecretKey = 'bot_token' | 'password' | 'token' | 'app_token' | 'user_key' | 'api_token';
const SECRET_KEYS: readonly SecretKey[] = ['bot_token', 'password', 'token', 'app_token', 'user_key', 'api_token'];

/* ───────── Push sinks (ntfy, Gotify, Pushover; #145) ───────── */

export type PushType = 'ntfy' | 'gotify' | 'pushover';
export const isPushType = (t: string): t is PushType => t === 'ntfy' || t === 'gotify' || t === 'pushover';

export interface PriorityOption {
  value: number;
  label: string;
}

/** A push service's priority scale: the range the server accepts, the mockup's defaults and choices. */
export interface PriorityScale {
  min: number;
  max: number;
  defaults: SinkPriorities;
  options: readonly PriorityOption[];
}

const opt = (value: number, label: string): PriorityOption => ({ value, label });

/** The mockup's NTFY_PRI, GOTIFY_PRI, PO_PRI and DEFAULTS. */
export const PRIORITY_SCALES: Readonly<Record<PushType, PriorityScale>> = {
  ntfy: { min: 1, max: 5, defaults: { info: 3, warn: 4, critical: 5 }, options: [opt(5, '5 · max'), opt(4, '4 · high'), opt(3, '3 · default'), opt(2, '2 · low'), opt(1, '1 · min')] },
  gotify: { min: 0, max: 10, defaults: { info: 2, warn: 5, critical: 8 }, options: [opt(10, '10'), opt(8, '8 · high'), opt(5, '5 · normal'), opt(2, '2 · low'), opt(0, '0 · silent')] },
  pushover: { min: -2, max: 1, defaults: { info: -1, warn: 0, critical: 1 }, options: [opt(1, '1 · high'), opt(0, '0 · normal'), opt(-1, '−1 · quiet'), opt(-2, '−2 · no alert')] },
};

/** The choices of a priority select; a stored value off the mockup's list (e.g. Gotify 7) is kept as a choice. */
export function priorityOptions(type: PushType, current: number): PriorityOption[] {
  const o = PRIORITY_SCALES[type].options;
  if (o.some((x) => x.value === current)) return [...o];
  return [...o, opt(current, String(current).replace('-', '−'))].sort((a, b) => b.value - a.value);
}

/** Pushover emergency bounds (the cloud's): retry 30–3600 s, expire from retry up to 10800 s. */
export const EMERGENCY_RETRY_MIN = 30;
export const EMERGENCY_RETRY_MAX = 3600;
export const EMERGENCY_EXPIRE_MAX = 10800;
export const EMERGENCY_DEFAULT: PushoverEmergency = { retry_sec: 60, expire_sec: 3600 };
export const RETRY_OPTIONS: readonly PriorityOption[] = [opt(30, '30 s'), opt(60, '1 min'), opt(300, '5 min')];
export const EXPIRE_OPTIONS: readonly PriorityOption[] = [opt(1800, '30 min'), opt(3600, '1 h'), opt(10800, '3 h')];

/** The choices of an emergency select, keeping a stored value off the list. */
export function secondsOptions(list: readonly PriorityOption[], current: number): PriorityOption[] {
  if (list.some((x) => x.value === current)) return [...list];
  return [...list, opt(current, `${current} s`)].sort((a, b) => a.value - b.value);
}

export const NTFY_TOPIC = /^[A-Za-z0-9_-]{1,64}$/;
export const PUSHOVER_KEY = /^[A-Za-z0-9]{30}$/;
export const PUSHOVER_DEVICE = /^[A-Za-z0-9_-]{1,25}$/;
export const DEFAULT_NTFY_SERVER = 'https://ntfy.sh';

const TOPIC_ALPHABET = 'abcdefghijklmnopqrstuvwxyz234567';
/** A long random ntfy topic, "za-" plus 20 lowercase base32 characters (100 bits). */
export function randomTopic(): string {
  const bytes = new Uint8Array(20);
  globalThis.crypto.getRandomValues(bytes);
  // 256 is a multiple of 32, so the modulo is unbiased.
  return `za-${[...bytes].map((b) => TOPIC_ALPHABET[b % 32]).join('')}`;
}

export type FieldKey =
  | 'name'
  | 'route_tags'
  | 'min_severity'
  | 'chat_id'
  | 'bot_token'
  | 'url'
  | 'transport'
  | 'members'
  | 'to'
  | 'host'
  | 'port'
  | 'tls'
  | 'username'
  | 'password'
  | 'from'
  | 'server_url'
  | 'topic'
  | 'token'
  | 'app_token'
  | 'user_key'
  | 'api_token'
  | 'device'
  | 'priorities'
  | 'emergency';

export type FieldErrors = Partial<Record<FieldKey, string>>;

export interface SinkDraft {
  type: string;
  name: string;
  route_tags: string[];
  min_severity: Severity;
  /** Telegram: the chat, as typed (fixed once created). */
  chat_id: string;
  /** Telegram: a new bot token, or "" to keep the stored one. */
  bot_token: string;
  url: string;
  transport: EmailTransport;
  /** Transport cloud: user IDs of project members. */
  members: string[];
  /** Transport smtp: addresses. */
  to: string[];
  host: string;
  port: number;
  tls: SmtpTls;
  username: string;
  /** A new SMTP password, or "" to keep the stored one. */
  password: string;
  from: string;
  /** ntfy, Gotify: the server. */
  server_url: string;
  /** ntfy: the topic. */
  topic: string;
  /** ntfy: a new access token, or "" to keep the stored one (or to have none). */
  token: string;
  /** ntfy: remove the stored access token on save. */
  clear_token: boolean;
  /** Gotify: a new app token, or "" to keep the stored one. */
  app_token: string;
  /** Pushover: a new user key, or "" to keep the stored one. */
  user_key: string;
  /** Pushover: a new API token, or "" to keep the stored one. */
  api_token: string;
  /** Pushover: one device, or "" for all. */
  device: string;
  /** ntfy, Gotify, Pushover: the priority per severity, on the type's scale. */
  priorities: SinkPriorities;
  /** Pushover: emergency priority for critical issues. */
  emergency: boolean;
  retry_sec: number;
  expire_sec: number;
  /** Stored secrets the user chose to replace (edit only). */
  replacing: SecretKey[];
}

/** A new sink's draft. `members` preselects recipients for an email sink (the user, usually). */
export function newDraft(type: string, members: readonly string[] = []): SinkDraft {
  return {
    type,
    name: '',
    route_tags: [],
    min_severity: 'info',
    chat_id: '',
    bot_token: '',
    url: '',
    transport: 'cloud',
    members: [...members],
    to: [],
    host: '',
    port: 587,
    tls: 'starttls',
    username: '',
    password: '',
    from: '',
    server_url: type === 'ntfy' ? DEFAULT_NTFY_SERVER : '',
    topic: '',
    token: '',
    clear_token: false,
    app_token: '',
    user_key: '',
    api_token: '',
    device: '',
    priorities: isPushType(type) ? { ...PRIORITY_SCALES[type].defaults } : { info: 0, warn: 0, critical: 0 },
    emergency: false,
    retry_sec: EMERGENCY_DEFAULT.retry_sec,
    expire_sec: EMERGENCY_DEFAULT.expire_sec,
    replacing: [],
  };
}

const asTls = (v: string): SmtpTls => (v === 'tls' ? 'tls' : 'starttls');
/** Whether `v` is a threshold this build knows; a newer server may store another. */
export const isKnownSeverity = (v: string): v is Severity => (SEVERITIES as readonly string[]).includes(v);

/** The draft of an existing sink. Secrets start empty: they are write-only. */
export function draftFromSink(s: Sink): SinkDraft {
  const d = newDraft(s.type);
  d.name = s.name;
  d.route_tags = [...s.route_tags];
  // Raw, even when unknown: the form shows it and toPatch leaves it alone.
  d.min_severity = s.min_severity;
  if (s.telegram) d.chat_id = String(s.telegram.chat_id);
  if (s.webhook) d.url = s.webhook.url;
  if (s.email) {
    d.transport = s.email.transport === 'smtp' ? 'smtp' : 'cloud';
    d.members = [...s.email.members];
    d.to = [...s.email.to];
    const smtp = s.email.smtp;
    if (smtp) {
      d.host = smtp.host;
      d.port = smtp.port;
      d.tls = asTls(smtp.tls);
      d.username = smtp.username;
      d.from = smtp.from;
    }
  }
  if (s.ntfy) {
    d.server_url = s.ntfy.server_url;
    d.topic = s.ntfy.topic;
    d.priorities = { ...s.ntfy.priorities };
  }
  if (s.gotify) {
    d.server_url = s.gotify.server_url;
    d.priorities = { ...s.gotify.priorities };
  }
  if (s.pushover) {
    d.device = s.pushover.device;
    d.priorities = { ...s.pushover.priorities };
    const em = s.pushover.emergency;
    d.emergency = !!em;
    if (em) {
      d.retry_sec = em.retry_sec;
      d.expire_sec = em.expire_sec;
    }
  }
  return d;
}

/**
 * Whether two versions of a sink carry the same settings the form edits or diffs against: what
 * draftFromSink reads, plus which secrets are stored. Status, `enabled` and the masked secret
 * previews are not settings: a refresh that changes only them leaves an open form alone.
 */
export function sameConfig(a: Sink, b: Sink): boolean {
  if (a.id !== b.id) return false;
  if (JSON.stringify(draftFromSink(a)) !== JSON.stringify(draftFromSink(b))) return false;
  return SECRET_KEYS.every((k) => secretStored(a, k) === secretStored(b, k));
}

/** Whether `original` has this secret stored (Telegram's is "" when its config did not open). */
export function secretStored(original: Sink | null, key: SecretKey): boolean {
  if (!original) return false;
  switch (key) {
    case 'bot_token':
      return !!original.telegram?.bot_token;
    case 'password':
      return original.email?.transport === 'smtp' && !!original.email.smtp?.password_set;
    case 'token':
      return !!original.ntfy?.token;
    case 'app_token':
      return !!original.gotify?.app_token;
    case 'user_key':
      return !!original.pushover?.user_key;
    case 'api_token':
      return !!original.pushover?.api_token;
  }
}

/** The masked preview of a stored secret ("••••AbCd"), or "" (the SMTP password shows none). */
export function secretPreview(s: Sink | null, key: SecretKey): string {
  if (!s) return '';
  switch (key) {
    case 'bot_token':
      return s.telegram?.bot_token ?? '';
    case 'token':
      return s.ntfy?.token ?? '';
    case 'app_token':
      return s.gotify?.app_token ?? '';
    case 'user_key':
      return s.pushover?.user_key ?? '';
    case 'api_token':
      return s.pushover?.api_token ?? '';
    default:
      return '';
  }
}

/**
 * How a secret field shows: `set` (masked, with Replace), `replacing` (input plus Keep current),
 * or `new` (a plain input: creating, or nothing stored).
 */
export function secretMode(draft: SinkDraft, original: Sink | null, key: SecretKey): 'set' | 'replacing' | 'new' {
  if (!secretStored(original, key)) return 'new';
  return draft.replacing.includes(key) ? 'replacing' : 'set';
}

/** The secret's value to send, or undefined to keep the stored one. */
function secretToSend(draft: SinkDraft, original: Sink | null, key: SecretKey): string | undefined {
  const v = draft[key];
  if (secretMode(draft, original, key) === 'set') return undefined;
  return v === '' ? undefined : v;
}

/** Shown when host, port or username changed while a stored password would be kept. */
export const PASSWORD_AGAIN = 'Replace the password and enter it again: it is needed again when the host, port or username changes.';

/** The SMTP fields whose change makes the cloud require the password again. */
export function smtpMoved(draft: SinkDraft, original: Sink | null): boolean {
  const o = original?.email?.smtp;
  if (!o || original?.email?.transport !== 'smtp') return false;
  return draft.host.trim() !== o.host || draft.port !== o.port || draft.username.trim() !== o.username;
}

/** Shown when the server URL changed while a stored ntfy or Gotify token would be kept. */
export const TOKEN_AGAIN = 'Replace the token and enter it again: it is needed again when the server changes.';

/** The ntfy or Gotify server URL changed from the stored one. */
export function serverMoved(draft: SinkDraft, original: Sink | null): boolean {
  const o = draft.type === 'ntfy' ? original?.ntfy : draft.type === 'gotify' ? original?.gotify : null;
  return !!o && draft.server_url.trim() !== o.server_url;
}

/** The token whose stored value would follow a moved server: ntfy's (unless removed) or Gotify's. */
export function tokenAgain(draft: SinkDraft, original: Sink | null): boolean {
  const key: SecretKey | null = draft.type === 'ntfy' ? 'token' : draft.type === 'gotify' ? 'app_token' : null;
  if (!key || (key === 'token' && draft.clear_token)) return false;
  return secretMode(draft, original, key) === 'set' && serverMoved(draft, original);
}

/** Route tags as the protocol accepts them (protocol.ValidateRouteTags). */
export function routeTagError(tags: readonly string[]): string | null {
  if (tags.length > MAX_ROUTE_TAGS) return `At most ${MAX_ROUTE_TAGS} route tags.`;
  for (const t of tags) {
    if (!t || t.length > MAX_ROUTE_TAG_LEN || !/^[a-z0-9_-]+$/.test(t)) return `“${t}”: 1–${MAX_ROUTE_TAG_LEN} characters of a–z, 0–9, _ and -.`;
  }
  return new Set(tags).size === tags.length ? null : 'Each route tag once.';
}

/** A typed tag as the protocol stores it: trimmed and lower-cased. */
export function normalizeTag(raw: string): string {
  return raw.trim().toLowerCase();
}

/** The checks the form runs before sending. The server checks everything again. */
export function validateDraft(draft: SinkDraft, original: Sink | null): FieldErrors {
  const e: FieldErrors = {};
  if ([...draft.name.trim()].length > MAX_NAME_CHARS) e.name = `At most ${MAX_NAME_CHARS} characters.`;
  const tagErr = routeTagError(draft.route_tags);
  if (tagErr) e.route_tags = tagErr;
  if (!isKnownSeverity(draft.min_severity) && draft.min_severity !== original?.min_severity) e.min_severity = 'Pick a minimum severity.';

  switch (draft.type) {
    case 'telegram': {
      if (!original) {
        const id = Number(draft.chat_id.trim());
        if (!/^-?\d+$/.test(draft.chat_id.trim()) || id === 0 || !Number.isSafeInteger(id)) e.chat_id = 'A numeric chat ID, e.g. -1002184220913.';
      }
      const mode = secretMode(draft, original, 'bot_token');
      if (mode === 'replacing' && draft.bot_token === '') e.bot_token = 'Enter the new token, or keep the current one.';
      else if (!original && draft.bot_token === '') e.bot_token = 'Required.';
      break;
    }
    case 'webhook': {
      const url = draft.url.trim();
      if (!url) e.url = 'Required.';
      else if (!/^https:\/\/[^/?#\s]+/i.test(url)) e.url = 'Cloud delivers over https:// only.';
      break;
    }
    case 'email': {
      if (draft.transport === 'cloud') {
        if (draft.members.length === 0) e.members = 'Pick at least one member.';
        else if (draft.members.length > MAX_RECIPIENTS) e.members = `At most ${MAX_RECIPIENTS} members.`;
        break;
      }
      if (draft.to.length === 0) e.to = 'Add at least one recipient.';
      else if (draft.to.length > MAX_RECIPIENTS) e.to = `At most ${MAX_RECIPIENTS} recipients.`;
      else if (draft.to.some((a) => !looksLikeEmail(a))) e.to = 'Each recipient is one address, e.g. name@example.com.';
      else if (new Set(draft.to.map(normalizeEmail)).size !== draft.to.length) e.to = 'Each address once.';
      if (!draft.host.trim()) e.host = 'Required.';
      if (!SMTP_PORTS.includes(draft.port)) e.port = 'Ports 25, 465, 587 or 2525.';
      if (!draft.from.trim()) e.from = 'Required.';
      if (draft.username.trim() !== '') {
        const mode = secretMode(draft, original, 'password');
        const typed = draft.password !== '';
        if (mode === 'replacing' && !typed) e.password = 'Enter the new password, or keep the current one.';
        else if (mode === 'new' && !typed) e.password = 'A username needs a password.';
        else if (mode === 'set' && smtpMoved(draft, original)) e.password = PASSWORD_AGAIN;
      }
      break;
    }
    case 'ntfy':
    case 'gotify':
    case 'pushover':
      pushErrors(draft, original, e);
      break;
    default:
      break;
  }
  return e;
}

function serverUrlError(raw: string): string | null {
  const url = raw.trim();
  if (!url) return 'Required.';
  if (!/^https:\/\/[^/?#\s]+/i.test(url)) return 'Cloud delivers over https:// only.';
  return null;
}

/** A required (or replaced) secret: typed, or kept. */
function secretError(draft: SinkDraft, original: Sink | null, key: SecretKey, required: boolean): string | null {
  const mode = secretMode(draft, original, key);
  // Trimmed, like the payload: a blank value would be sent as "" and kept by the server.
  const blank = draft[key].trim() === '';
  if (mode === 'replacing' && blank) return 'Enter the new value, or keep the current one.';
  if (mode === 'new' && required && blank) return 'Required.';
  return null;
}

function pushErrors(draft: SinkDraft, original: Sink | null, e: FieldErrors) {
  const type = draft.type as PushType;
  const set = (k: FieldKey, msg: string | null) => {
    if (msg) e[k] = msg;
  };
  if (type === 'ntfy' || type === 'gotify') set('server_url', serverUrlError(draft.server_url));
  if (type === 'ntfy') {
    const topic = draft.topic.trim();
    if (!topic) e.topic = 'Required.';
    else if (!NTFY_TOPIC.test(topic)) e.topic = 'Up to 64 letters, digits, _ and -.';
    if (!draft.clear_token) set('token', secretError(draft, original, 'token', false));
  }
  if (type === 'gotify') set('app_token', secretError(draft, original, 'app_token', true));
  if (tokenAgain(draft, original)) e[type === 'ntfy' ? 'token' : 'app_token'] = TOKEN_AGAIN;
  if (type === 'pushover') {
    for (const key of ['user_key', 'api_token'] as const) {
      const err = secretError(draft, original, key, true);
      if (err) e[key] = err;
      else if (secretMode(draft, original, key) !== 'set' && draft[key] !== '' && !PUSHOVER_KEY.test(draft[key].trim())) e[key] = '30 letters and digits.';
    }
    const device = draft.device.trim();
    if (device && !PUSHOVER_DEVICE.test(device)) e.device = 'Up to 25 letters, digits, _ and -.';
    if (draft.emergency) {
      const { retry_sec: r, expire_sec: x } = draft;
      if (!Number.isInteger(r) || r < EMERGENCY_RETRY_MIN || r > EMERGENCY_RETRY_MAX) e.emergency = `Repeat every ${EMERGENCY_RETRY_MIN} s to 1 h.`;
      else if (!Number.isInteger(x) || x < r || x > EMERGENCY_EXPIRE_MAX) e.emergency = 'Give up after at least one repeat and at most 3 h.';
    }
  }
  const scale = PRIORITY_SCALES[type];
  if (SEVERITIES.some((sv) => !Number.isInteger(draft.priorities[sv]) || draft.priorities[sv] < scale.min || draft.priorities[sv] > scale.max)) {
    e.priorities = `Priorities from ${scale.min} to ${scale.max}.`;
  }
}

function smtpInput(draft: SinkDraft, original: Sink | null): SmtpInput {
  const username = draft.username.trim();
  const out: SmtpInput = { host: draft.host.trim(), port: draft.port, tls: draft.tls, from: draft.from.trim() };
  if (username) {
    out.username = username;
    const pw = secretToSend(draft, original, 'password');
    if (pw !== undefined) out.password = pw;
  }
  return out;
}

/** The POST .../sinks body. */
export function toCreateInput(draft: SinkDraft): NewSinkInput {
  const base: NewSinkInput = { type: draft.type, name: draft.name.trim(), route_tags: [...draft.route_tags], min_severity: draft.min_severity };
  switch (draft.type) {
    case 'telegram':
      return { ...base, telegram: { bot_token: draft.bot_token, chat_id: Number(draft.chat_id.trim()) } };
    case 'webhook':
      return { ...base, webhook: { url: draft.url.trim() } };
    case 'email':
      return {
        ...base,
        email: draft.transport === 'cloud'
          ? { transport: 'cloud', members: [...draft.members] }
          : { transport: 'smtp', to: draft.to.map((a) => a.trim()), smtp: smtpInput(draft, null) },
      };
    case 'ntfy':
      return {
        ...base,
        ntfy: { server_url: draft.server_url.trim(), topic: draft.topic.trim(), ...(draft.token ? { token: draft.token.trim() } : {}), priorities: { ...draft.priorities } },
      };
    case 'gotify':
      return { ...base, gotify: { server_url: draft.server_url.trim(), app_token: draft.app_token.trim(), priorities: { ...draft.priorities } } };
    case 'pushover':
      return {
        ...base,
        pushover: {
          user_key: draft.user_key.trim(),
          api_token: draft.api_token.trim(),
          device: draft.device.trim(),
          priorities: { ...draft.priorities },
          ...(draft.emergency ? { emergency: { retry_sec: draft.retry_sec, expire_sec: draft.expire_sec } } : {}),
        },
      };
    default:
      return base;
  }
}

/**
 * `priorities` is sent whole when any severity changed: the cloud replaces the object (all three
 * keys required), so a stale draft can carry back another editor's change to a different severity.
 * Accepted, like `emergency`'s pair of bounds; the window is one concurrent edit of the same block.
 */
const samePriorities = (a: SinkPriorities, b: SinkPriorities | undefined) => !!b && SEVERITIES.every((k) => a[k] === b[k]);

const sameList = (a: readonly string[], b: readonly string[]) => a.length === b.length && a.every((x, i) => x === b[i]);

/**
 * The PATCH body for `original`. Name, route tags and min_severity are always sent (min_severity
 * only once it is a known value: an unknown stored one is kept); the kind block carries only what
 * changed, and a secret only when the user replaced it. With `onlyChanged` (the sink changed on the
 * server since `original`), name, tags and min_severity are sent only when they differ from
 * `original` too, so saving never reverts someone else's edit of a field the user left alone.
 */
export function toPatch(draft: SinkDraft, original: Sink, onlyChanged = false): SinkPatch {
  const was = draftFromSink(original);
  const patch: SinkPatch = {};
  const name = draft.name.trim();
  if (!onlyChanged || name !== was.name.trim()) patch.name = name;
  if (!onlyChanged || !sameList(draft.route_tags, was.route_tags)) patch.route_tags = [...draft.route_tags];
  if (isKnownSeverity(draft.min_severity) && (!onlyChanged || draft.min_severity !== was.min_severity)) patch.min_severity = draft.min_severity;
  switch (draft.type) {
    case 'telegram': {
      const token = secretToSend(draft, original, 'bot_token');
      if (token !== undefined) patch.telegram = { bot_token: token };
      break;
    }
    case 'webhook':
      if (draft.url.trim() !== original.webhook?.url) patch.webhook = { url: draft.url.trim() };
      break;
    case 'email': {
      const o = original.email;
      if (!o || draft.transport !== o.transport) {
        // A new transport starts from an empty config on the server: send all of it.
        const full = toCreateInput({ ...draft, replacing: [] }).email!;
        if (full.smtp) full.smtp = smtpInput(draft, null);
        patch.email = full;
        break;
      }
      const email: NonNullable<SinkPatch['email']> = {};
      if (draft.transport === 'cloud') {
        if (!sameList(draft.members, o.members)) email.members = [...draft.members];
      } else {
        const to = draft.to.map((a) => a.trim());
        if (!sameList(to, o.to)) email.to = to;
        const os = o.smtp;
        const smtp: Partial<SmtpInput> = {};
        if (draft.host.trim() !== os?.host) smtp.host = draft.host.trim();
        if (draft.port !== os?.port) smtp.port = draft.port;
        if (draft.tls !== os?.tls) smtp.tls = draft.tls;
        if (draft.username.trim() !== os?.username) smtp.username = draft.username.trim();
        if (draft.from.trim() !== os?.from) smtp.from = draft.from.trim();
        const pw = secretToSend(draft, original, 'password');
        if (pw !== undefined && draft.username.trim()) smtp.password = pw;
        if (Object.keys(smtp).length) email.smtp = smtp;
      }
      if (Object.keys(email).length) patch.email = email;
      break;
    }
    case 'ntfy': {
      const o = original.ntfy;
      const ntfy: NonNullable<SinkPatch['ntfy']> = {};
      if (draft.server_url.trim() !== o?.server_url) ntfy.server_url = draft.server_url.trim();
      if (draft.topic.trim() !== o?.topic) ntfy.topic = draft.topic.trim();
      if (!samePriorities(draft.priorities, o?.priorities)) ntfy.priorities = { ...draft.priorities };
      if (draft.clear_token) {
        if (secretStored(original, 'token')) ntfy.clear_token = true;
      } else {
        const token = secretToSend(draft, original, 'token');
        if (token !== undefined) ntfy.token = token.trim();
      }
      if (Object.keys(ntfy).length) patch.ntfy = ntfy;
      break;
    }
    case 'gotify': {
      const o = original.gotify;
      const gotify: NonNullable<SinkPatch['gotify']> = {};
      if (draft.server_url.trim() !== o?.server_url) gotify.server_url = draft.server_url.trim();
      if (!samePriorities(draft.priorities, o?.priorities)) gotify.priorities = { ...draft.priorities };
      const token = secretToSend(draft, original, 'app_token');
      if (token !== undefined) gotify.app_token = token.trim();
      if (Object.keys(gotify).length) patch.gotify = gotify;
      break;
    }
    case 'pushover': {
      const o = original.pushover;
      const po: NonNullable<SinkPatch['pushover']> = {};
      for (const key of ['user_key', 'api_token'] as const) {
        const v = secretToSend(draft, original, key);
        if (v !== undefined) po[key] = v.trim();
      }
      if (draft.device.trim() !== o?.device) po.device = draft.device.trim();
      if (!samePriorities(draft.priorities, o?.priorities)) po.priorities = { ...draft.priorities };
      const em = o?.emergency ?? null;
      if (!draft.emergency) {
        if (em) po.emergency = null;
      } else if (!em || em.retry_sec !== draft.retry_sec || em.expire_sec !== draft.expire_sec) {
        po.emergency = { retry_sec: draft.retry_sec, expire_sec: draft.expire_sec };
      }
      if (Object.keys(po).length) patch.pushover = po;
      break;
    }
    default:
      break;
  }
  return patch;
}

/* ───────── Refusals ───────── */

/** The server's 400 message without the store's "invalid input: " prefix. */
export function serverMessage(message: string): string {
  return message.replace(/^invalid input:\s*/i, '');
}

const FIELD_PATTERNS: readonly [RegExp, FieldKey][] = [
  [/^webhook(\.url|: URL)/i, 'url'],
  [/^telegram\.bot_token/i, 'bot_token'],
  [/^telegram\.chat_id/i, 'chat_id'],
  [/^email\.members/i, 'members'],
  [/^email\.to\b|^email: invalid recipients/i, 'to'],
  [/^email\.smtp\.password|^email: SMTP username and password/i, 'password'],
  [/^email\.smtp\.username/i, 'username'],
  [/^email\.smtp\.host|^email: SMTP host/i, 'host'],
  [/^email: SMTP port/i, 'port'],
  [/^email: SMTP tls/i, 'tls'],
  [/^email\.smtp\.from|^email: SMTP from/i, 'from'],
  [/^email\.smtp\b/i, 'host'],
  [/^email\.transport/i, 'transport'],
  [/^(ntfy|gotify)(\.server_url|: server)/i, 'server_url'],
  [/^ntfy(\.topic|: topic)/i, 'topic'],
  [/^ntfy(\.(token|clear_token)|: (access )?token)/i, 'token'],
  [/^gotify(\.app_token|: app token)/i, 'app_token'],
  [/^pushover(\.user_key|: user key)/i, 'user_key'],
  [/^pushover(\.api_token|: api token)/i, 'api_token'],
  [/^pushover(\.device|: device)/i, 'device'],
  [/^pushover(\.emergency|: emergency)/i, 'emergency'],
  [/^(ntfy|gotify|pushover)(\.priorities|: priorit)/i, 'priorities'],
  [/^route_tags/i, 'route_tags'],
  [/^min_severity/i, 'min_severity'],
  [/^name\b/i, 'name'],
];

/** The form field a 400 message names (`webhook.url: …`, `email.smtp.password must …`), if any. */
export function fieldOfMessage(message: string): FieldKey | null {
  const m = serverMessage(message);
  return FIELD_PATTERNS.find(([re]) => re.test(m))?.[1] ?? null;
}

export type SinkAction = 'create' | 'save' | 'toggle' | 'delete' | 'test' | 'rotate';

export interface SinkFailure {
  /** The field the message belongs next to (400 only), else null for the form-level note. */
  field: FieldKey | null;
  text: string;
  /** Epoch ms before which the action stays disabled (429), if any. */
  retryAt: number | null;
}

/** "in 21 min", "in 40 s". */
export function retryIn(retryAt: number, now: number): string {
  const sec = Math.max(1, Math.ceil((retryAt - now) / 1000));
  return sec < 90 ? `in ${sec} s` : `in ${Math.ceil(sec / 60)} min`;
}

/** What a failed sinks request says, and where. */
export function describeSinkError(err: unknown, action: SinkAction, now: number): SinkFailure {
  const res = describeRequestFailure(err, now, {
    failed: 'Something went wrong. Try again.',
    rateLimited: action === 'test' ? 'Too many tests: 10 per sink and 30 per project each hour.' : 'Too many requests right now.',
    serverDown: (status) => `The server couldn’t ${action === 'test' ? 'send the test' : 'save the change'} (${status}). Nothing changed; try again.`,
  });
  if (!(res instanceof ApiError)) {
    const text = res.retryAt !== null && action === 'test' ? `${res.message} Try again ${retryIn(res.retryAt, now)}.` : res.message;
    return { field: null, text, retryAt: res.retryAt };
  }
  const fail = (text: string, field: FieldKey | null = null): SinkFailure => ({ field, text, retryAt: null });
  switch (res.status) {
    case 400: {
      const msg = serverMessage(res.message);
      return fail(msg ? msg.charAt(0).toUpperCase() + msg.slice(1) : 'The server refused the input.', fieldOfMessage(res.message));
    }
    case 403:
      return fail('Your role doesn’t allow this. Owners and editors add, change, test and delete sinks.');
    case 404:
      return fail('This sink no longer exists. Reload to see the current sinks.');
    case 409:
      return action === 'create' ? fail('A sink for this chat already exists in this project.', 'chat_id') : fail(serverMessage(res.message) || 'Conflict. Reload and try again.');
    default:
      return fail(`The request failed (${res.status}). Try again.`);
  }
}

/* ───────── Recipients ───────── */

/** A project member as the email form lists it. */
export interface MemberOption {
  user_id: string;
  name: string;
  /** The address (cloud) or the role (demo). */
  sub: string;
  is_you: boolean;
}

/** Cloud members (TeamMember) or the demo's ProjectMember list as form options, you first. */
export function memberOptions(
  members: readonly ({ user_id: string; role: string } & ({ email: string } | { name: string; is_you: boolean }))[],
  meId: string | null,
): MemberOption[] {
  const out = members.map((m): MemberOption => {
    if ('email' in m) return { user_id: m.user_id, name: m.email, sub: m.role, is_you: m.user_id === meId };
    return { user_id: m.user_id, name: m.name, sub: m.role, is_you: m.is_you };
  });
  return out.sort((a, b) => Number(b.is_you) - Number(a.is_you));
}

/**
 * Adds typed recipients (comma, space or semicolon separated) to `to`, lower-casing nothing (the
 * server compares case-insensitively), skipping duplicates, up to MAX_RECIPIENTS.
 */
export function addRecipients(to: readonly string[], raw: string): string[] {
  const out = [...to];
  for (const a of raw.split(/[\s,;]+/).map((x) => x.trim()).filter(Boolean)) {
    if (out.length >= MAX_RECIPIENTS) break;
    if (!out.some((x) => normalizeEmail(x) === normalizeEmail(a))) out.push(a);
  }
  return out;
}

/** How the sink drawer opens: at the type picker, or on a saved sink's form. */
export type DrawerStart = { kind: 'add' } | { kind: 'edit'; sink: Sink };
