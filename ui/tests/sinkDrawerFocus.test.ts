/**
 * Keyboard focus in the sink drawer (#183, #179 review P3-4): it enters the drawer on open, stays
 * inside while its steps and fields change, and goes back to the trigger on close.
 */
import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { fakeServer, json, signedIn } from './adrFixtures';
import { mountRoot, resetSingletons, settle } from './helpers';

const HOOK_ID = 'webhook:01jf6q8z3k9m2v0000000000ab';
const hook = {
  id: HOOK_ID, type: 'webhook', name: 'n8n', route_tags: ['ops'], enabled: true, min_severity: 'warn',
  webhook: { url: 'https://n8n.example.com/hook', secret: '••••x9Q2' }, created_at: '2026-12-01T10:00:00Z', status: {},
};
const mail = {
  id: 'email:01jf6q8z3k9m2v0000000000cd', type: 'email', name: 'Backup mailbox', route_tags: [], enabled: true, min_severity: 'info',
  email: { transport: 'smtp', to: ['a@example.com', 'b@example.com'], smtp: { host: 'smtp.example.com', port: 587, tls: 'starttls', username: 'alerts', password: '••••', from: 'x@example.com' } },
  created_at: '2026-12-01T10:00:00Z', status: {},
};

let w: VueWrapper;
const get = (testid: string) => w.find(`[data-testid="${testid}"]`);
const focused = () => (document.activeElement as HTMLElement | null)?.getAttribute('data-testid') ?? document.activeElement?.tagName;

/**
 * happy-dom looks a form up by the wrong identity (it wraps forms in a Proxy), so `nextSibling` of a
 * form is always null and Vue cannot remove the form step. Browsers are fine; the drawer has one form.
 */
function fixFormSiblings() {
  Object.defineProperty(HTMLFormElement.prototype, 'nextSibling', {
    configurable: true,
    get(this: HTMLFormElement) {
      const all = [...(this.parentNode?.childNodes ?? [])];
      const i = all.findIndex((n) => n.nodeName === 'FORM');
      return i < 0 ? null : (all[i + 1] ?? null);
    },
  });
}

/** Clicks like a browser: the button gets focus first. */
async function press(testid: string) {
  (get(testid).element as HTMLElement).focus();
  expect(focused()).toBe(testid);
  await get(testid).trigger('click');
  await settle();
}
const esc = () => {
  window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }));
  return settle();
};

async function mount(first: unknown[], extra: Record<string, unknown> = {}) {
  const state: { sinks: unknown[]; create?: () => Response } = { sinks: first };
  const base = signedIn('cloud');
  const server = fakeServer({
    ...base,
    '/api/v1/server': { ...(base['/api/v1/server'] as object), sink_types: ['email', 'telegram', 'webhook'] },
    '/api/v1/projects': { projects: [{ id: 'home', name: 'Home', role: 'owner' }] },
    '/api/v1/projects/home/issues': { issues: [] },
    '/api/v1/projects/home/members': { members: [] },
    '/api/v1/projects/home/sinks': (_: string, init?: RequestInit) => (init?.method === 'POST' ? state.create!() : json(state.sinks)),
    ...extra,
  });
  const ctx = await buildApi({ mode: 'http', fetch: server.fetch, cloudUrl: 'https://cloud.zeroaggro.example' });
  w = (await mountRoot('/home/sinks', ctx)).wrapper;
  await vi.waitFor(() => expect(get(first.length ? 'sink-card' : 'sinks-empty').exists()).toBe(true));
  return state;
}

describe('sink drawer focus', () => {
  beforeEach(resetSingletons);
  afterEach(() => {
    w.unmount();
    document.body.innerHTML = '';
    Reflect.deleteProperty(HTMLFormElement.prototype, 'nextSibling');
  });

  it('enters on open and returns to Add sink on Esc, from every step', async () => {
    await mount([]);
    for (const step of [null, 'pick-webhook', 'pick-homeassistant']) {
      await press('add-sink');
      expect(focused()).toBe('drawer-close');
      if (step) await press(step);
      expect(get('sink-drawer').element.contains(document.activeElement)).toBe(true);
      await esc();
      expect(get('sink-drawer').exists()).toBe(false);
      expect(focused()).toBe('add-sink');
    }
  });

  it('goes Back to the card that opened the step', async () => {
    fixFormSiblings();
    await mount([]);
    await press('add-sink');
    for (const [card, back] of [['pick-webhook', 'drawer-back'], ['pick-homeassistant', 'relay-back'], ['pick-lan', 'drawer-back']] as const) {
      await press(card);
      await press(back);
      expect(focused()).toBe(card);
    }
  });

  it('follows Replace and Keep current of a secret, and removing a recipient', async () => {
    await mount([mail]);
    await press('sink-edit');
    await press('f-password-replace');
    expect(focused()).toBe('f-password');
    await press('f-password-keep');
    expect(focused()).toBe('f-password-replace');

    const remove = get('f-to').find('button');
    (remove.element as HTMLElement).focus();
    await remove.trigger('click');
    await settle();
    expect(focused()).toBe('f-to-input');
  });

  it('stays in the drawer when the focused control vanishes', async () => {
    await mount([hook]);
    await press('sink-edit');
    await get('f-new-tag').setValue('zz');
    await get('f-new-tag').trigger('keydown', { key: 'Enter' });
    const chip = () => w.findAll('[data-testid="f-tags"] button').find((b) => b.text() === 'zz');
    (chip()!.element as HTMLElement).focus();
    await chip()!.trigger('click');
    await settle();
    expect(chip()).toBeUndefined();
    expect(focused()).toBe('sink-drawer');
  });

  it('keeps Save and Send test focusable while they do nothing', async () => {
    let answer = (_: Response) => {};
    await mount([hook], { [`/api/v1/projects/home/sinks/${encodeURIComponent(HOOK_ID)}/test`]: () => new Promise<Response>((r) => (answer = r)) });
    await press('sink-edit');
    // A browser drops focus from a button that turns `disabled`; happy-dom does not, so check the attribute.
    await press('sink-test');
    expect(get('sink-test').attributes()).toMatchObject({ 'aria-disabled': 'true' });
    expect(get('sink-test').attributes('disabled')).toBeUndefined();
    expect(get('sink-save').attributes('disabled')).toBeUndefined();
    answer(json({ result: 'ok', at: '2026-12-13T12:00:00Z' }));
    await vi.waitFor(() => expect(get('sink-test-result').exists()).toBe(true));
    expect(focused()).toBe('sink-test');
  });

  it.each(['sink-delete', 'drawer-delete'])('moves to Add sink after a delete from %s, whose trigger is gone', async (from) => {
    const state = await mount([hook], { [`/api/v1/projects/home/sinks/${encodeURIComponent(HOOK_ID)}`]: () => new Response(null, { status: 204 }) });
    if (from === 'drawer-delete') await press('sink-edit');
    await press(from);
    state.sinks = [];
    await press('confirm-ok');
    await vi.waitFor(() => expect(get('sinks-empty').exists()).toBe(true));
    await settle();
    expect(get('sink-drawer').exists()).toBe(false);
    expect(focused()).toBe('add-sink');
  });

  it('closes on deleting the sink it has just created', async () => {
    const state = await mount([], { [`/api/v1/projects/home/sinks/${encodeURIComponent(HOOK_ID)}`]: () => new Response(null, { status: 204 }) });
    const list = state.sinks;
    state.create = () => {
      state.sinks = [hook];
      return json({ ...hook, secret: 'whsec_example' }, 201);
    };
    await press('add-sink');
    await press('pick-webhook');
    await get('f-url').setValue('https://n8n.example.com/hook');
    await press('sink-save');
    await vi.waitFor(() => expect(get('secret-once-dialog').exists()).toBe(true));
    await press('secret-ack');
    await press('secret-done');
    expect(get('sink-drawer').element.contains(document.activeElement)).toBe(true);
    await press('drawer-delete');
    state.sinks = list;
    await press('confirm-ok');
    await vi.waitFor(() => expect(get('sink-drawer').exists()).toBe(false));
    await settle();
    expect(focused()).toBe('add-sink');
  });
});
