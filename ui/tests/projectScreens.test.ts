/**
 * Project lifecycle screens (#249, approved mockup docs/mockups/zeroaggro-projects.html): the
 * switcher and New project (P1), Project settings (P2), Delete project and the zero-projects
 * state (P3), a fresh project's Overview (P4) and the Account row (P5).
 */
import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { createFixtureApi } from '../src/api/fixture';
import { invalidateQueries } from '../src/queries/cache';
import { adrError, fakeServer, json, signedIn } from './adrFixtures';
import { rateLimited, track, unmountAll } from './authHarness';
import { mountApp, mountRoot, resetSingletons, settle } from './helpers';
import { deferred, fakeProject, lifecycleCloud, mountLifecycle } from './projectHarness';

const T = (id: string) => `[data-testid="${id}"]`;
const P = '/api/v1/projects';
const GAME = `${P}/game`;
const RULE = 'Enter a name for the project (1 to 100 characters).';

const home = (over = {}) => fakeProject('home', 'Home', over);
const game = (over = {}) => fakeProject('game', 'Game Server', over);
const outpost = () => fakeProject('outpost', 'Outpost', { role: 'viewer', mine: false, others: ['alex@example.com'] });

const text = (w: VueWrapper, id: string) => w.find(T(id)).text().replace(/\s+/g, ' ');
const has = (w: VueWrapper, id: string) => w.find(T(id)).exists();
const disabled = (w: VueWrapper, id: string) => w.find<HTMLButtonElement>(T(id)).element.disabled;
async function click(w: VueWrapper, id: string) {
  await w.find(T(id)).trigger('click');
  await settle();
}
const focused = () => (document.activeElement as HTMLElement | null)?.dataset.testid ?? null;

beforeEach(resetSingletons);
afterEach(() => {
  unmountAll();
  vi.useRealTimers();
});

/* ───────── P1 ───────── */

async function openMenu(w: VueWrapper) {
  await w.find('.proj-btn').trigger('click');
  await settle();
}
async function openCreate(w: VueWrapper) {
  await openMenu(w);
  await click(w, 'menu-new-project');
}
async function create(w: VueWrapper, name: string) {
  await w.find(T('create-project-name')).setValue(name);
  await w.find(`${T('create-project-dialog')} form`).trigger('submit');
  await settle();
}

describe('project switcher (P1)', () => {
  it('offers New project with the owned quota, and the role in joined projects', async () => {
    const { wrapper } = await mountLifecycle(lifecycleCloud([home(), game(), outpost()]), '/home/dashboard');
    await openMenu(wrapper);
    // Outpost is listed but not owned.
    expect(text(wrapper, 'menu-quota')).toBe('2 / 3 owned');
    expect(wrapper.find(T('menu-quota')).classes()).not.toContain('full');
    expect(disabled(wrapper, 'menu-new-project')).toBe(false);
    const rows = wrapper.findAll('.menu [role="menuitemradio"]').map((r) => r.text());
    expect(rows[2]).toContain('you’re a viewer');
    expect(rows[0]).not.toContain('you’re');
  });

  it('a cloud from before the quotas: no counter, creating still works', async () => {
    const server = lifecycleCloud([home()], { quotas: false });
    const { wrapper } = await mountLifecycle(server, '/home/dashboard');
    await openCreate(wrapper);
    expect(has(wrapper, 'create-project-quota')).toBe(false);
    await create(wrapper, 'Starfall');
    expect(server.sent('POST', P)).toEqual([{ name: 'Starfall' }]);
  });

  it('the relay has no New project; the demo’s is disabled', async () => {
    const relay = fakeServer({ ...signedIn('relay'), [P]: { projects: [{ id: 'home', name: 'Home', role: 'owner' }] }, [`${P}/home/issues`]: () => json({ issues: [] }) });
    const r = track(await mountRoot('/home/dashboard', await buildApi({ mode: 'http', fetch: relay.fetch })));
    await openMenu(r.wrapper);
    expect(has(r.wrapper, 'menu-new-project')).toBe(false);
    unmountAll();
    resetSingletons();
    const demo = track(await mountApp('/home/dashboard', createFixtureApi()));
    await openMenu(demo.wrapper);
    expect(disabled(demo.wrapper, 'menu-new-project')).toBe(true);
  });
});

describe('New project dialog (P1)', () => {
  it('creates a trimmed name, opens the new Overview, updates the quota and says so', async () => {
    const server = lifecycleCloud([home()]);
    const { wrapper, router } = await mountLifecycle(server, '/home/team');
    await openCreate(wrapper);
    expect(wrapper.find('.menu').isVisible()).toBe(false);
    expect(focused()).toBe('create-project-name');
    expect(text(wrapper, 'create-project-quota')).toBe('Using 1 of 3 owned projects on Trial. Projects you only joined don’t count.');
    expect(wrapper.findAll('.pips i.on')).toHaveLength(1);

    await create(wrapper, '  Starfall ');
    expect(server.sent('POST', P)).toEqual([{ name: 'Starfall' }]);
    expect(router.currentRoute.value.fullPath).toBe('/p2/dashboard');
    expect(has(wrapper, 'create-project-dialog')).toBe(false);
    expect(text(wrapper, 'toast')).toBe('Project Starfall created.');
    expect(wrapper.find('.proj-btn .proj-name').text()).toBe('Starfall');
    await openMenu(wrapper);
    expect(text(wrapper, 'menu-quota')).toBe('2 / 3 owned');
  });

  it('checks the name before sending and clears the message once it is fine', async () => {
    const server = lifecycleCloud([home()]);
    const { wrapper } = await mountLifecycle(server, '/home/dashboard');
    await openCreate(wrapper);
    await create(wrapper, '   ');
    expect(text(wrapper, 'create-project-name-error')).toBe(RULE);
    expect(wrapper.find(T('create-project-name')).attributes('aria-invalid')).toBe('true');
    await create(wrapper, 'x'.repeat(101));
    expect(text(wrapper, 'create-project-name-error')).toBe(RULE);
    await wrapper.find(T('create-project-name')).setValue('ok');
    expect(has(wrapper, 'create-project-name-error')).toBe(false);
    expect(server.sent('POST', P)).toEqual([]);
  });

  it('while creating: can’t be sent twice or closed', async () => {
    const server = lifecycleCloud([home()]);
    const answer = deferred();
    server.state.override[`POST ${P}`] = () => answer.promise;
    const { wrapper } = await mountLifecycle(server, '/home/dashboard');
    await openCreate(wrapper);
    await create(wrapper, 'Starfall');
    expect(text(wrapper, 'create-project-submit')).toBe('Creating…');
    expect(disabled(wrapper, 'create-project-cancel')).toBe(true);
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }));
    await wrapper.find(`${T('create-project-dialog')} form`).trigger('submit');
    await settle();
    expect(has(wrapper, 'create-project-dialog')).toBe(true);
    expect(server.sent('POST', P)).toHaveLength(1);
    answer.resolve(json(adrError('invalid_request', 'bad', 'name'), 400));
    await settle();
    // The server's refusal lands on the field, which keeps the typed name.
    expect(text(wrapper, 'create-project-name-error')).toBe(RULE);
    expect(wrapper.find<HTMLInputElement>(T('create-project-name')).element.value).toBe('Starfall');
    expect(focused()).toBe('create-project-name');
  });

  it('at the limit it explains and can’t submit', async () => {
    const server = lifecycleCloud([home()], { tier: 'free', max: 1 });
    const { wrapper } = await mountLifecycle(server, '/home/dashboard');
    await openMenu(wrapper);
    expect(wrapper.find(T('menu-quota')).classes()).toContain('full');
    await click(wrapper, 'menu-new-project');
    expect(text(wrapper, 'create-project-limit')).toBe('You own 1 of 1 project on Free. To create another one, delete a project you no longer use or move to a larger plan.');
    expect(disabled(wrapper, 'create-project-name')).toBe(true);
    expect(disabled(wrapper, 'create-project-submit')).toBe(true);
    expect(has(wrapper, 'create-project-isolation')).toBe(false);
    expect(text(wrapper, 'create-project-cancel')).toBe('Close');
    await wrapper.find(`${T('create-project-dialog')} form`).trigger('submit');
    expect(server.sent('POST', P)).toEqual([]);
  });

  it('the limit was reached elsewhere meanwhile: the refusal refreshes the quota', async () => {
    const server = lifecycleCloud([home()], { max: 2 });
    const { wrapper } = await mountLifecycle(server, '/home/dashboard');
    await openCreate(wrapper);
    server.state.projects.push(game());
    await create(wrapper, 'Starfall');
    expect(text(wrapper, 'create-project-limit')).toContain('You own 2 of 2 projects on Trial.');
    expect(has(wrapper, 'create-project-error')).toBe(false);
  });

  it('429: keeps the name, counts down and re-enables', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    const server = lifecycleCloud([home()]);
    server.state.override[`POST ${P}`] = () => rateLimited(180);
    const { wrapper } = await mountLifecycle(server, '/home/dashboard');
    await openCreate(wrapper);
    await create(wrapper, 'Starfall');
    expect(text(wrapper, 'create-project-error')).toBe('Nothing was created. Too many new projects in a short time.');
    expect(text(wrapper, 'create-project-error-wait')).toBe('Try again in 3 min.');
    expect(disabled(wrapper, 'create-project-submit')).toBe(true);
    // Editing the name doesn't hide why the button is off.
    await wrapper.find(T('create-project-name')).setValue('Starfall 2');
    expect(has(wrapper, 'create-project-error')).toBe(true);
    vi.advanceTimersByTime(180_000);
    await settle();
    expect(disabled(wrapper, 'create-project-submit')).toBe(false);
  });

  it('a lost answer: says it is unclear and reloads the projects', async () => {
    const server = lifecycleCloud([home()]);
    server.state.override[`POST ${P}`] = () => Promise.reject(new TypeError('network'));
    const { wrapper } = await mountLifecycle(server, '/home/dashboard');
    await openCreate(wrapper);
    const before = server.sent('GET', P).length;
    await create(wrapper, 'Starfall');
    expect(text(wrapper, 'create-project-error')).toContain('It’s unclear whether the project was created.');
    expect(server.sent('GET', P).length).toBe(before + 1);
  });

  it('Esc, Cancel and the scrim close it; focus returns to the switcher', async () => {
    const { wrapper } = await mountLifecycle(lifecycleCloud([home()]), '/home/dashboard');
    const closers = [
      () => window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })),
      () => wrapper.find(T('create-project-cancel')).trigger('click'),
      () => wrapper.find(T('create-project-scrim')).trigger('mousedown'),
    ];
    for (const close of closers) {
      await openCreate(wrapper);
      expect(has(wrapper, 'create-project-dialog')).toBe(true);
      await close();
      await settle();
      expect(has(wrapper, 'create-project-dialog')).toBe(false);
      expect(document.activeElement).toBe(wrapper.find('.proj-btn').element);
    }
  });

  it('the toast goes away by itself or when dismissed', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'], shouldAdvanceTime: true });
    const { wrapper } = await mountLifecycle(lifecycleCloud([home()], { max: 9 }), '/home/dashboard');
    await openCreate(wrapper);
    await create(wrapper, 'One');
    expect(has(wrapper, 'toast')).toBe(true);
    await vi.advanceTimersByTimeAsync(5000);
    expect(has(wrapper, 'toast')).toBe(false);
    await openCreate(wrapper);
    await create(wrapper, 'Two');
    await click(wrapper, 'toast-dismiss');
    expect(has(wrapper, 'toast')).toBe(false);
  });
});

/* ───────── P2 ───────── */

async function rename(w: VueWrapper, name: string) {
  await w.find(T('project-name')).setValue(name);
  await w.find(T('rename-project-form')).trigger('submit');
  await settle();
}

describe('Project settings (P2)', () => {
  it('owner: renames in place; the shell follows at once', async () => {
    const server = lifecycleCloud([home(), game()]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    expect(disabled(wrapper, 'project-name-save')).toBe(true);
    await wrapper.find(T('project-name')).setValue(' Game Server ');
    expect(disabled(wrapper, 'project-name-save')).toBe(true);

    await rename(wrapper, '  Game Server EU ');
    expect(server.sent('PATCH', GAME)).toEqual([{ name: 'Game Server EU' }]);
    expect(text(wrapper, 'project-name-saved')).toBe('Saved');
    expect(wrapper.find<HTMLInputElement>(T('project-name')).element.value).toBe('Game Server EU');
    expect(wrapper.find('.proj-btn .proj-name').text()).toBe('Game Server EU');
    expect(wrapper.find('.tb-proj b').text()).toBe('Game Server EU');
    expect(disabled(wrapper, 'project-name-save')).toBe(true);
    await wrapper.find(T('project-name')).setValue('Again');
    expect(has(wrapper, 'project-name-saved')).toBe(false);
  });

  it('an unusable name can’t be saved', async () => {
    const server = lifecycleCloud([game()]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    await rename(wrapper, '  ');
    expect(text(wrapper, 'project-name-error')).toBe(RULE);
    expect(disabled(wrapper, 'project-name-save')).toBe(true);
    expect(server.sent('PATCH', GAME)).toEqual([]);
  });

  it('a failed save keeps the draft and never shows Saved, and clears the error once a refetch confirms it', async () => {
    const server = lifecycleCloud([game()]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    server.state.override[`PATCH ${GAME}`] = () => Promise.reject(new TypeError('network'));
    await rename(wrapper, 'New');
    expect(text(wrapper, 'project-name-error')).toBe('Couldn’t confirm that the name was saved. Check your connection and try again.');
    expect(wrapper.find<HTMLInputElement>(T('project-name')).element.value).toBe('New');
    expect(has(wrapper, 'project-name-saved')).toBe(false);
    expect(wrapper.find('.proj-btn .proj-name').text()).toBe('Game Server');

    // If the write actually landed before the connection dropped, the next refetch clears the stale error.
    server.state.projects[0]!.name = 'New';
    invalidateQueries();
    await settle();
    expect(has(wrapper, 'project-name-error')).toBe(false);
    expect(wrapper.find('.proj-btn .proj-name').text()).toBe('New');
  });

  it('429 on a rename waits for Retry-After', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    const server = lifecycleCloud([game()]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    server.state.override[`PATCH ${GAME}`] = () => rateLimited(30);
    await rename(wrapper, 'New');
    expect(text(wrapper, 'project-name-error')).toBe('The name wasn’t saved. Too many requests right now. Try again in 30 s.');
    expect(disabled(wrapper, 'project-name-save')).toBe(true);
    vi.advanceTimersByTime(30_000);
    await settle();
    expect(disabled(wrapper, 'project-name-save')).toBe(false);
  });

  it('plan and quotas: pending invitations take member seats, a full plan blocks inviting', async () => {
    const server = lifecycleCloud([game({ others: ['alex@example.com'], pending: ['sam@example.com'], agents: 1, apps: 1 })]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    expect(text(wrapper, 'project-plan')).toBe('Trial');
    expect(text(wrapper, 'quota-agents')).toBe('Agents1 / 10');
    expect(text(wrapper, 'quota-members')).toBe('Members3 / 3');
    expect(wrapper.find(T('quota-members')).classes()).toContain('full');
    expect(wrapper.find(T('quota-agents')).classes()).not.toContain('full');
    expect(text(wrapper, 'quota-apps')).toBe('Analytics apps1 / 3');
    expect(text(wrapper, 'quota-note')).toBe('At the Trial limit: Members. Pending invitations count: 2 members and 1 invitation.');
    expect(text(wrapper, 'project-ownership')).toBe('You own this project · its quotas come from your Trial plan');
    expect(text(wrapper, 'project-events')).toBe('100,000 events / app / day · resets 00:00 UTC');
    expect(text(wrapper, 'project-retention')).toBe('30 days of raw events · 365 days of daily rollups');
    expect(wrapper.findAll('.kv2.plan dt').map((d) => d.text())).toEqual(['Ownership', 'Analytics events', 'Analytics retention']);

    expect(text(wrapper, 'seats-full')).toContain('All 3 seats of the Trial plan are taken.');
    expect(disabled(wrapper, 'invite-email')).toBe(true);
    expect(disabled(wrapper, 'invite-submit')).toBe(true);
  });

  it.each(['editor', 'viewer'] as const)('%s: reads everything, changes nothing and never learns who pays', async (role) => {
    const server = lifecycleCloud([home(), fakeProject('game', 'Outpost', { role, mine: false, others: ['alex@example.com'] })]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    expect(text(wrapper, 'project-name-ro')).toBe('Outpost');
    expect(text(wrapper, 'project-owners-only')).toBe('Only owners can rename or delete this project.');
    expect(has(wrapper, 'rename-project-form')).toBe(false);
    expect(has(wrapper, 'delete-project')).toBe(false);
    expect(text(wrapper, 'project-ownership')).toBe('Billed to another account');
    expect(wrapper.find(T('project-settings')).text()).not.toContain('@');
    expect(text(wrapper, 'quota-note')).toBe('Pending invitations take member seats too; only owners see them.');
    // Owner-only reads are never tried.
    expect(server.sent('GET', `${GAME}/invitations`)).toEqual([]);
    expect(server.sent('GET', `${GAME}/deletion`)).toEqual([]);
  });

  it('an owner who doesn’t pay for the project can rename it but isn’t told who does', async () => {
    const server = lifecycleCloud([game({ mine: false, others: ['alex@example.com'] })]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    expect(has(wrapper, 'rename-project-form')).toBe(true);
    expect(text(wrapper, 'project-ownership')).toBe('Billed to another account');
  });

  it('without the details the name still works; without analytics its rows are gone', async () => {
    const server = lifecycleCloud([game()]);
    server.state.override[`GET ${GAME}`] = () => json(adrError('not_found', 'old server'), 404);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    expect(has(wrapper, 'project-details-error')).toBe(true);
    await rename(wrapper, 'New');
    expect(text(wrapper, 'project-name-saved')).toBe('Saved');

    unmountAll();
    resetSingletons();
    const plain = await mountLifecycle(lifecycleCloud([game()], { analytics: false }), '/game/team');
    expect(has(plain.wrapper, 'quota-apps')).toBe(false);
    expect(has(plain.wrapper, 'project-retention')).toBe(false);
    expect(has(plain.wrapper, 'project-ownership')).toBe(true);
  });

  it('switching projects shows the other one’s name and quotas, no draft left over', async () => {
    const { wrapper, router } = await mountLifecycle(lifecycleCloud([home({ agents: 4 }), game({ agents: 1 })]), '/game/team');
    await wrapper.find(T('project-name')).setValue('half typed');
    await router.push('/home/team');
    await settle();
    expect(wrapper.find<HTMLInputElement>(T('project-name')).element.value).toBe('Home');
    expect(text(wrapper, 'quota-agents')).toBe('Agents4 / 10');
  });

  it('the relay and the demo have no project settings or deletion', async () => {
    const { wrapper } = track(await mountApp('/game/team', createFixtureApi()));
    expect(has(wrapper, 'members')).toBe(true);
    expect(has(wrapper, 'project-settings')).toBe(false);
    expect(has(wrapper, 'delete-project')).toBe(false);
  });
});

/* ───────── P3 ───────── */

async function confirmDelete(w: VueWrapper, name: string, shared = false) {
  if (shared) await w.find(T('delp-also-shared')).setValue(true);
  await w.find(T('delp-name')).setValue(name);
  await w.find(`${T('delete-project-dialog')} form`).trigger('submit');
  await settle();
}
const DEL = `${GAME}/deletion`;

describe('Delete project (P3)', () => {
  it('private project: exact counts, the exact name, then the next project with a toast', async () => {
    const server = lifecycleCloud([home(), game({ agents: 2, sources: 6, sinks: 1, apps: 0, pending: ['x@example.com'] })]);
    const { wrapper, router } = await mountLifecycle(server, '/game/team');
    await click(wrapper, 'delete-project-open');
    expect(wrapper.findAll(`${T('delp-list')} li`).map((l) => l.text().replace(/\s+/g, ' '))).toEqual([
      '2 agents · with metrics and ingest tokensdeleted',
      '6 sources · with their issues and historydeleted',
      '1 sink · any posted Telegram messages are removeddeleted',
      '1 pending invitationcancelled',
      'Your account and your other projectsstay',
    ]);
    expect(has(wrapper, 'delp-conflict')).toBe(false);
    expect(focused()).toBe('delp-name');
    expect(disabled(wrapper, 'delp-submit')).toBe(true);
    await confirmDelete(wrapper, 'game server');
    expect(disabled(wrapper, 'delp-submit')).toBe(true);
    expect(server.sent('DELETE', GAME)).toEqual([]);

    await confirmDelete(wrapper, ' Game Server ');
    expect(server.sent('DELETE', GAME)).toEqual([{ confirm_name: 'Game Server', delete_shared: false }]);
    expect(router.currentRoute.value.fullPath).toBe('/home/dashboard');
    expect(text(wrapper, 'toast')).toBe('Game Server was deleted.');
    expect(has(wrapper, 'delete-project-dialog')).toBe(false);
    await openMenu(wrapper);
    expect(wrapper.findAll('.menu [role="menuitemradio"]')).toHaveLength(1);
    expect(text(wrapper, 'menu-quota')).toBe('1 / 3 owned');
  });

  it('a navigation failure after DELETE still removes the project, closes the dialog and shows the toast', async () => {
    const server = lifecycleCloud([home(), game()]);
    const { wrapper, router } = await mountLifecycle(server, '/game/team');
    await click(wrapper, 'delete-project-open');
    vi.spyOn(router, 'replace').mockRejectedValueOnce(new Error('chunk load failed'));
    await confirmDelete(wrapper, 'Game Server');
    expect(server.sent('DELETE', GAME)).toEqual([{ confirm_name: 'Game Server', delete_shared: false }]);
    expect(has(wrapper, 'delete-project-dialog')).toBe(false);
    expect(has(wrapper, 'delp-error')).toBe(false);
    expect(text(wrapper, 'toast')).toBe('Game Server was deleted.');
    await openMenu(wrapper);
    expect(wrapper.findAll('.menu [role="menuitemradio"]')).toHaveLength(1);
  });

  it('a navigation failure after POST /projects still adds the project, closes the dialog and shows the toast', async () => {
    const server = lifecycleCloud([home()]);
    const { wrapper, router } = await mountLifecycle(server, '/home/dashboard');
    await openMenu(wrapper);
    await click(wrapper, 'menu-new-project');
    vi.spyOn(router, 'push').mockRejectedValueOnce(new Error('chunk load failed'));
    await wrapper.find(T('create-project-name')).setValue('Starfall');
    await wrapper.find(`${T('create-project-dialog')} form`).trigger('submit');
    await settle();
    expect(has(wrapper, 'create-project-dialog')).toBe(false);
    expect(text(wrapper, 'toast')).toBe('Project Starfall created.');
    await openMenu(wrapper);
    expect(wrapper.findAll('.menu [role="menuitemradio"]')).toHaveLength(2);
  });

  it('counts afresh every time it opens', async () => {
    const server = lifecycleCloud([home(), game({ agents: 1 })]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    const answer = deferred();
    server.state.override[`GET ${DEL}`] = () => answer.promise;
    await click(wrapper, 'delete-project-open');
    expect(has(wrapper, 'delp-loading')).toBe(true);
    expect(has(wrapper, 'delp-submit')).toBe(false);
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }));
    await settle();
    expect(has(wrapper, 'delete-project-dialog')).toBe(false);
    expect(focused()).toBe('delete-project-open');

    delete server.state.override[`GET ${DEL}`];
    server.state.projects[1]!.agents = 5;
    await click(wrapper, 'delete-project-open');
    expect(text(wrapper, 'delp-row-agents')).toContain('5 agents');
    expect(server.sent('GET', DEL)).toHaveLength(2);
  });

  it('shared project: names the others and needs the box as well', async () => {
    const server = lifecycleCloud([home(), game({ others: ['alex@example.com', 'sam@example.com'] })]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    expect(text(wrapper, 'delete-project')).toContain('for every member');
    await click(wrapper, 'delete-project-open');
    expect(text(wrapper, 'delp-conflict')).toContain('2 other people use this project');
    expect(text(wrapper, 'delp-others')).toBe('alex@example.com, sam@example.com');
    await wrapper.find(T('delp-name')).setValue('Game Server');
    expect(disabled(wrapper, 'delp-submit')).toBe(true);
    await wrapper.find(T('delp-also-shared')).setValue(true);
    expect(disabled(wrapper, 'delp-submit')).toBe(false);
    expect(text(wrapper, 'delp-submit')).toBe('Delete for all 3 members');
    await confirmDelete(wrapper, 'Game Server', true);
    expect(server.sent('DELETE', GAME)).toEqual([{ confirm_name: 'Game Server', delete_shared: true }]);
  });

  it('409: someone joined meanwhile; nothing is deleted until the user agrees', async () => {
    const server = lifecycleCloud([home(), game()]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    await click(wrapper, 'delete-project-open');
    server.state.projects[1]!.others = ['new@example.com'];
    await confirmDelete(wrapper, 'Game Server');
    expect(text(wrapper, 'delp-notice')).toBe('Other people use this project too. Nothing was deleted; check who would lose it.');
    expect(text(wrapper, 'delp-others')).toBe('new@example.com');
    expect(focused()).toBe('delp-also-shared');
    expect(disabled(wrapper, 'delp-submit')).toBe(true);
    await confirmDelete(wrapper, 'Game Server', true);
    expect(server.sent('DELETE', GAME)).toEqual([
      { confirm_name: 'Game Server', delete_shared: false },
      { confirm_name: 'Game Server', delete_shared: true },
    ]);
    expect(server.state.projects.map((p) => p.id)).toEqual(['home']);
  });

  it('409 and the new list can’t be read either: the members come from the 409', async () => {
    const server = lifecycleCloud([home(), game()]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    await click(wrapper, 'delete-project-open');
    server.state.projects[1]!.others = ['new@example.com'];
    server.state.override[`GET ${DEL}`] = () => json(adrError('unavailable', 'x'), 503);
    await confirmDelete(wrapper, 'Game Server');
    expect(text(wrapper, 'delp-others')).toBe('new@example.com');
  });

  it('the box covers only the people it named: a change of members sends no DELETE', async () => {
    const server = lifecycleCloud([home(), game({ others: ['alex@example.com'] })]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    await click(wrapper, 'delete-project-open');
    server.state.projects[1]!.others = ['alex@example.com', 'sam@example.com'];
    await confirmDelete(wrapper, 'Game Server', true);
    expect(server.sent('DELETE', GAME)).toEqual([]);
    expect(text(wrapper, 'delp-notice')).toContain('members changed while this was open');
    expect(wrapper.find<HTMLInputElement>(T('delp-also-shared')).element.checked).toBe(false);
    expect(text(wrapper, 'delp-others')).toContain('sam@example.com');
  });

  it('the members can’t be read right before the DELETE: nothing was sent, and it says so', async () => {
    const server = lifecycleCloud([home(), game({ others: ['alex@example.com'] })]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    await click(wrapper, 'delete-project-open');
    server.state.override[`GET ${DEL}`] = () => Promise.reject(new TypeError('network'));
    await confirmDelete(wrapper, 'Game Server', true);
    expect(server.sent('DELETE', GAME)).toEqual([]);
    expect(text(wrapper, 'delp-error')).toBe('Nothing was deleted. Couldn’t reach the server. Check the connection and try again.');
  });

  it('renamed meanwhile: shows the new name and asks for it', async () => {
    const server = lifecycleCloud([home(), game()]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    await click(wrapper, 'delete-project-open');
    server.state.projects[1]!.name = 'Game EU';
    await confirmDelete(wrapper, 'Game Server');
    expect(text(wrapper, 'delp-notice')).toBe('The project was renamed to “Game EU” while this was open. Nothing was deleted.');
    expect(text(wrapper, 'delp-name-error')).toBe('This isn’t the project’s current name.');
    expect(disabled(wrapper, 'delp-submit')).toBe(true);
    await confirmDelete(wrapper, 'Game EU');
    expect(server.state.projects.map((p) => p.id)).toEqual(['home']);
  });

  it('a lost answer to the DELETE says it is unclear', async () => {
    const server = lifecycleCloud([home(), game()]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    await click(wrapper, 'delete-project-open');
    server.state.override[`DELETE ${GAME}`] = () => json(adrError('internal', 'x'), 502);
    await confirmDelete(wrapper, 'Game Server');
    expect(text(wrapper, 'delp-error')).toContain('It’s unclear whether the project was deleted.');
    expect(has(wrapper, 'toast')).toBe(false);
  });

  it('can’t load the counts: retries; no longer an owner: only closes', async () => {
    const server = lifecycleCloud([home(), game()]);
    const { wrapper } = await mountLifecycle(server, '/game/team');
    server.state.override[`GET ${DEL}`] = () => json(adrError('unavailable', 'down'), 503);
    await click(wrapper, 'delete-project-open');
    expect(text(wrapper, 'delp-load-error')).toContain('Couldn’t load what would be deleted.');
    server.state.override[`GET ${DEL}`] = () => json(adrError('forbidden', 'no'), 403);
    await click(wrapper, 'delp-retry');
    expect(text(wrapper, 'delp-blocked')).toContain('You are no longer an owner of this project.');
    expect(has(wrapper, 'delp-submit')).toBe(false);
  });
});

describe('no projects left (P3)', () => {
  it('deleting the last one leaves one action: create a project', async () => {
    const server = lifecycleCloud([game()], { tier: 'free', max: 1 });
    const { wrapper, router } = await mountLifecycle(server, '/game/team');
    await click(wrapper, 'delete-project-open');
    await confirmDelete(wrapper, 'Game Server');
    expect(router.currentRoute.value.path).toBe('/');
    expect(text(wrapper, 'toast')).toBe('Game Server was deleted.');
    expect(text(wrapper, 'no-projects')).toContain('No projects yet');
    expect(text(wrapper, 'no-projects-quota')).toBe('0 of 1 owned project used on Free');
    expect(text(wrapper, 'crumb-no-project')).toBe('No project');
    expect(wrapper.find('.side .nav').exists()).toBe(false);
    expect(wrapper.find('.tabs').exists()).toBe(false);
    expect(has(wrapper, 'side-new-project')).toBe(true);

    await click(wrapper, 'no-projects-create');
    await create(wrapper, 'Phoenix');
    expect(router.currentRoute.value.fullPath).toBe('/p1/dashboard');
    expect(wrapper.find('.side .nav').exists()).toBe(true);
    expect(has(wrapper, 'no-projects')).toBe(false);
  });

  it('a direct link with no projects shows the same, and Account stays reachable', async () => {
    const { wrapper, router } = await mountLifecycle(lifecycleCloud([]), '/gone/sources');
    expect(router.currentRoute.value.path).toBe('/');
    expect(has(wrapper, 'no-projects')).toBe(true);
    // The view shortcuts have nowhere to go.
    window.dispatchEvent(new KeyboardEvent('keydown', { key: '3' }));
    await settle();
    expect(router.currentRoute.value.path).toBe('/');
    await router.push('/account');
    await settle();
    expect(text(wrapper, 'account-projects')).toBe('Owner of 0 of 3 projects · Trial · member of 0');
    await click(wrapper, 'side-new-project');
    expect(has(wrapper, 'create-project-dialog')).toBe(true);
  });
});

/* ───────── P4 ───────── */

describe('fresh project (P4)', () => {
  const fresh = (over = {}) => game({ agents: 0, sources: 0, sinks: 0, apps: 0, ...over });

  it('offers a device and an app, and opens the app form from it', async () => {
    const { wrapper, router } = await mountLifecycle(lifecycleCloud([fresh()]), '/game/dashboard');
    expect(text(wrapper, 'onboarding')).toContain('Add a device');
    expect(text(wrapper, 'onboarding')).toContain('Add an app');
    expect(wrapper.find('.vh').text()).toContain('Nothing reports to Game Server yet.');
    expect(wrapper.find('.clear').exists()).toBe(false);
    expect(wrapper.find('.hist').exists()).toBe(false);
    await click(wrapper, 'onboard-app');
    expect(has(wrapper, 'create-form')).toBe(true);
    // The hint is used once: a reload or Back doesn't open the form again.
    expect(router.currentRoute.value.fullPath).toBe('/game/apps');
  });

  it.each([
    ['a device', { agents: 1 }],
    ['an app', { apps: 1 }],
  ])('is gone with %s', async (_what, over) => {
    const { wrapper } = await mountLifecycle(lifecycleCloud([fresh(over)]), '/game/dashboard');
    expect(wrapper.find('.clear').exists()).toBe(true);
    expect(has(wrapper, 'onboarding')).toBe(false);
    expect(wrapper.find('.clear').text()).not.toContain('Nothing reports to it yet.');
  });

  it('opens Add device from it, for an agent or a home relay', async () => {
    const { wrapper } = await mountLifecycle(lifecycleCloud([fresh()]), '/game/dashboard');
    await click(wrapper, 'add-device');
    expect(wrapper.find(T('kind-agent')).attributes('aria-checked')).toBe('true');
    await click(wrapper, 'drawer-close');
    await click(wrapper, 'add-relay');
    expect(wrapper.find(T('kind-relay')).attributes('aria-checked')).toBe('true');
  });

  it.each(['nodes', 'analytics/apps'])('never shows while the %s are unknown', async (what) => {
    const server = lifecycleCloud([fresh()]);
    server.state.override[`GET ${GAME}/${what}`] = () => json(adrError('unavailable', 'x'), 503);
    const { wrapper } = await mountLifecycle(server, '/game/dashboard');
    expect(has(wrapper, 'onboarding')).toBe(false);
  });

  it('a viewer of an empty project gets no buttons', async () => {
    const { wrapper } = await mountLifecycle(lifecycleCloud([fresh({ role: 'viewer', mine: false })]), '/game/dashboard');
    expect(has(wrapper, 'onboarding')).toBe(false);
    expect(wrapper.find('.clear').text()).toContain('Nothing reports to it yet.');
  });

  it('without analytics it offers the device only', async () => {
    const { wrapper } = await mountLifecycle(lifecycleCloud([fresh()], { analytics: false }), '/game/dashboard');
    expect(has(wrapper, 'add-device')).toBe(true);
    expect(has(wrapper, 'onboard-app')).toBe(false);
  });
});

/* ───────── P5 ───────── */

describe('Account: Projects row (P5)', () => {
  it('owned of max, the plan and the joined ones; New project opens the dialog', async () => {
    const { wrapper } = await mountLifecycle(lifecycleCloud([home(), game(), outpost()]), '/account');
    expect(text(wrapper, 'account-projects')).toBe('Owner of 2 of 3 projects · Trial · member of 1');
    expect(has(wrapper, 'account-limit')).toBe(false);
    wrapper.find<HTMLButtonElement>(T('account-new-project')).element.focus();
    await click(wrapper, 'account-new-project');
    expect(has(wrapper, 'create-project-dialog')).toBe(true);
    await click(wrapper, 'create-project-cancel');
    expect(focused()).toBe('account-new-project');
  });

  it('at the limit: disabled, with the way out in one described line', async () => {
    const { wrapper } = await mountLifecycle(lifecycleCloud([home(), outpost()], { tier: 'free', max: 1 }), '/account');
    expect(text(wrapper, 'account-projects')).toBe('Owner of 1 of 1 project · Free · member of 1');
    expect(text(wrapper, 'account-limit')).toBe('Limit reached');
    expect(disabled(wrapper, 'account-new-project')).toBe(true);
    const line = wrapper.find(T('account-limit-line'));
    expect(line.text().replace(/\s+/g, ' ')).toBe(
      'You own the 1 project your Free plan allows. Delete one you no longer use, or move to a larger plan, to create another. Projects you only joined don’t count.',
    );
    expect(wrapper.find(T('account-new-project')).attributes('aria-describedby')).toBe(line.attributes('id'));
  });
});
