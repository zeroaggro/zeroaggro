/**
 * Cloud members and invitations (approved mockup docs/mockups/zeroaggro-account.html, section b):
 * the members card on Team & Settings (B2), the invitation strip on Overview (B1) and the
 * switcher count, against a fake cloud that keeps its members and invitations in memory.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { createFixtureApi } from '../src/api/fixture';
import type { ProjectRole } from '../src/api/types';
import { adrCloudMe, adrError, fakeServer, json, signedIn } from './adrFixtures';
import { callsTo, rateLimited, track, unmountAll } from './authHarness';
import { mountApp, mountRoot, resetSingletons, settle } from './helpers';
import { invalidateQueries } from '../src/queries/cache';

const DAY = 24 * 60 * 60 * 1000;
const iso = (ms: number) => new Date(ms).toISOString();
const P = '/api/v1/projects/game';
const MINE = '/api/v1/invitations';

interface WireMember { user_id: string; email: string; role: ProjectRole; created_at: string }
interface WireInv { id: string; email: string; role: ProjectRole; invited_by: string | null; created_at: string; expires_at: string }
interface WireReceived { id: string; project: { id: string; name: string }; role: ProjectRole; invited_by_email: string | null; expires_at: string }

type Handler = (url: string, init?: RequestInit) => Response | Promise<Response>;
const method = (init?: RequestInit) => init?.method ?? 'GET';
const noContent = () => new Response(null, { status: 204 });

/**
 * A signed-in cloud (user u1, a@example.com) with project "game" where u1 has `role`. Members,
 * pending and received invitations live in `state`; `overrides` replace any route.
 */
function cloud(role: ProjectRole = 'owner', overrides: Record<string, Handler> = {}) {
  const now = Date.now();
  const state = {
    projects: [{ id: 'game', name: 'Game Server', role }],
    members: [
      { user_id: 'u1', email: 'a@example.com', role, created_at: '2026-03-03T09:00:00Z' },
      { user_id: 'u2', email: 'alex@example.com', role: 'editor', created_at: '2026-04-09T09:00:00Z' },
    ] as WireMember[],
    pending: [
      { id: 'inv1', email: 'kim@example.org', role: 'viewer', invited_by: 'u1', created_at: iso(now - 6 * DAY), expires_at: iso(now + 20 * 60 * 60 * 1000) },
    ] as WireInv[],
    mine: [
      { id: 'r1', project: { id: 'nas', name: 'Family NAS' }, role: 'viewer', invited_by_email: null, expires_at: iso(now + 2.5 * DAY) },
      { id: 'r2', project: { id: 'lab', name: 'Lab' }, role: 'editor', invited_by_email: 'alex@example.com', expires_at: iso(now + 5 * DAY) },
    ] as WireReceived[],
  };
  const answer = (id: string): Handler => () => {
    state.mine = state.mine.filter((i) => i.id !== id);
    return noContent();
  };
  const server = fakeServer({
    ...signedIn('cloud'),
    '/api/v1/projects': () => json({ projects: state.projects }),
    [`${P}/issues`]: json({ issues: [] }),
    [`${P}/sources`]: json({ sources: [] }),
    [`${P}/nodes`]: json({ nodes: [] }),
    [`${P}/members`]: () => json(state.members),
    [`${P}/members/u1`]: (_u: string, init?: RequestInit) => setRole('u1', init),
    [`${P}/members/u2`]: (_u: string, init?: RequestInit) => {
      if (method(init) === 'DELETE') {
        state.members = state.members.filter((m) => m.user_id !== 'u2');
        return noContent();
      }
      return setRole('u2', init);
    },
    [`${P}/invitations`]: (_u: string, init?: RequestInit) => {
      if (method(init) === 'GET') return json({ invitations: state.pending });
      const { email, role: r } = JSON.parse(String(init!.body)) as { email: string; role: ProjectRole };
      const inv: WireInv = { id: `inv${state.pending.length + 2}`, email, role: r, invited_by: 'u1', created_at: iso(Date.now()), expires_at: iso(Date.now() + 7 * DAY) };
      state.pending = [inv, ...state.pending];
      return json(inv, 201);
    },
    [`${P}/invitations/inv1`]: () => {
      state.pending = state.pending.filter((i) => i.id !== 'inv1');
      return noContent();
    },
    [MINE]: () => json({ invitations: state.mine }),
    [`${MINE}/r1/accept`]: answer('r1'),
    [`${MINE}/r1/decline`]: answer('r1'),
    [`${MINE}/r2/accept`]: () => {
      state.projects = [...state.projects, { id: 'lab', name: 'Lab', role: 'editor' }];
      return answer('r2')('');
    },
    [`${MINE}/r2/decline`]: answer('r2'),
    ...overrides,
  });
  function setRole(id: string, init?: RequestInit) {
    const { role: r } = JSON.parse(String(init!.body)) as { role: ProjectRole };
    state.members = state.members.map((m) => (m.user_id === id ? { ...m, role: r } : m));
    return json(state.members.find((m) => m.user_id === id));
  }
  return { ...server, state };
}

async function mountCloud(fetch: ReturnType<typeof cloud>['fetch'], path: string) {
  const ctx = await buildApi({ mode: 'http', fetch });
  return track(await mountRoot(path, ctx));
}

const conflict = () => json(adrError('conflict', 'conflict'), 409);
const T = (id: string) => `[data-testid="${id}"]`;

beforeEach(() => {
  resetSingletons();
});
afterEach(() => {
  unmountAll();
  vi.useRealTimers();
});

describe('members card, owner (mockup B2)', () => {
  it('lists members by email with (you) and the join date, and the pending invitations', async () => {
    const server = cloud();
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    const rows = wrapper.findAll(T('member'));
    expect(rows.map((r) => r.find('.m-t b').text())).toEqual(['a@example.com (you)', 'alex@example.com']);
    expect(rows[1]!.find('.m-t > span').text()).toBe('Joined 9 Apr 2026');
    // Everyone has a role select; nobody can remove themselves.
    expect(wrapper.findAll(T('member-role'))).toHaveLength(2);
    expect(rows[0]!.find(T('member-remove')).exists()).toBe(false);
    expect(rows[1]!.find(T('member-remove')).attributes('aria-label')).toBe('Remove alex@example.com');
    expect(wrapper.find(T('scope-shared')).text()).toContain('Shared · 2');

    expect(wrapper.find(T('pending-count')).text()).toBe('1');
    const line = wrapper.find(T('pending-line'));
    expect(line.text()).toMatch(/^Invited by you · expires (today|tomorrow)$/);
    expect(line.classes()).toContain('soon');
    expect(wrapper.find('.f-help').text()).toBe('We mail the address the same invitation whether or not it has an account. It expires after 7 days.');
  });

  it('invite: sends email and role, shows the note, clears the field and lists it', async () => {
    const server = cloud();
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    await wrapper.find(T('invite-email')).setValue('  sam@example.com ');
    await wrapper.find(T('invite-role')).setValue('viewer');
    await wrapper.find(T('invite-form')).trigger('submit');
    await settle();

    const posts = callsTo(server.fetch, `${P}/invitations`).filter((c) => c.init.method === 'POST');
    expect(posts.map((c) => JSON.parse(String(c.init.body)))).toEqual([{ email: 'sam@example.com', role: 'viewer' }]);
    expect(wrapper.find(T('invite-sent')).text()).toBe(
      'Invitation sent to sam@example.com. They sign in or create an account with that address, then accept it. It waits below until then.',
    );
    expect(wrapper.find<HTMLInputElement>(T('invite-email')).element.value).toBe('');
    expect(wrapper.find(T('pending-count')).text()).toBe('2');
    const fresh = wrapper.findAll(T('pending'))[0]!;
    expect(fresh.find('b').text()).toBe('sam@example.com');
    expect(fresh.classes()).toContain('hl');
  });

  it('invite defaults to editor and checks the address before sending', async () => {
    const server = cloud();
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    expect(wrapper.find<HTMLSelectElement>(T('invite-role')).element.value).toBe('editor');
    await wrapper.find(T('invite-email')).setValue('not an address');
    await wrapper.find(T('invite-form')).trigger('submit');
    await settle();
    expect(wrapper.find(T('invite-error')).text()).toBe('Enter a valid email address.');
    expect(callsTo(server.fetch, `${P}/invitations`).filter((c) => c.init.method === 'POST')).toHaveLength(0);
  });

  it('invite 409: an existing member vs the 100-pending cap', async () => {
    const server = cloud('owner', { [`${P}/invitations`]: (_u, init) => (method(init) === 'GET' ? json({ invitations: [] }) : conflict()) });
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    await wrapper.find(T('invite-email')).setValue('Alex@Example.com');
    await wrapper.find(T('invite-form')).trigger('submit');
    await settle();
    expect(wrapper.find(T('invite-error')).text()).toBe('Alex@Example.com is already a member of this project.');

    await wrapper.find(T('invite-email')).setValue('sam@example.com');
    await wrapper.find(T('invite-form')).trigger('submit');
    await settle();
    expect(wrapper.find(T('invite-error')).text()).toBe('This project has 100 pending invitations. Revoke some before you invite more.');
    expect(wrapper.find(T('invite-sent')).exists()).toBe(false);
  });

  it('invite 403 plan_limit_exceeded: the server’s limit as an upgrade hint', async () => {
    const msg = 'the project\'s plan does not include inviting members; upgrade the plan to share this project';
    const server = cloud('owner', {
      [`${P}/invitations`]: (_u, init) => (method(init) === 'GET' ? json({ invitations: [] }) : json(adrError('plan_limit_exceeded', msg), 403)),
    });
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    await wrapper.find(T('invite-email')).setValue('sam@example.com');
    await wrapper.find(T('invite-form')).trigger('submit');
    await settle();
    expect(wrapper.find(T('invite-error')).text()).toBe(`Member limit reached. ${msg}`);
    expect(wrapper.find(T('invite-sent')).exists()).toBe(false);
  });

  it('invite 429: counts down and keeps the submit disabled', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    const server = cloud('owner', { [`${P}/invitations`]: (_u, init) => (method(init) === 'GET' ? json({ invitations: [] }) : rateLimited(17 * 60)) });
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    await wrapper.find(T('invite-email')).setValue('sam@example.com');
    await wrapper.find(T('invite-form')).trigger('submit');
    await settle();
    expect(wrapper.find(T('invite-error')).text()).toBe('Too many invitations right now. Try again in 17 min.');
    expect(wrapper.find<HTMLButtonElement>(T('invite-submit')).element.disabled).toBe(true);
    await wrapper.find(T('invite-form')).trigger('submit');
    await settle();
    expect(callsTo(server.fetch, `${P}/invitations`).filter((c) => c.init.method === 'POST')).toHaveLength(1);

    vi.advanceTimersByTime(17 * 60 * 1000);
    await settle();
    expect(wrapper.find<HTMLButtonElement>(T('invite-submit')).element.disabled).toBe(false);
  });

  it('a role change saves on select and says "Saved"', async () => {
    const server = cloud();
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    await wrapper.findAll(T('member-role'))[1]!.setValue('owner');
    await settle();
    const patch = callsTo(server.fetch, `${P}/members/u2`);
    expect(patch.map((c) => [c.init.method, JSON.parse(String(c.init.body))])).toEqual([['PATCH', { role: 'owner' }]]);
    const row = wrapper.findAll(T('member'))[1]!;
    expect(row.find(T('member-saved')).text()).toBe('Saved');
    expect(row.find<HTMLSelectElement>(T('member-role')).element.value).toBe('owner');
  });

  it('the last owner: the select reverts and says why', async () => {
    const server = cloud('owner', { [`${P}/members/u1`]: conflict });
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    await wrapper.findAll(T('member-role'))[0]!.setValue('editor');
    await settle();
    expect(wrapper.find(T('member-error')).text()).toBe(
      'Game Server needs at least one owner. Make another member owner before you change your own role.',
    );
    expect(wrapper.findAll(T('member'))[0]!.find<HTMLSelectElement>(T('member-role')).element.value).toBe('owner');
    expect(wrapper.find(T('member-saved')).exists()).toBe(false);
  });

  it('403 on a role change: no longer an owner', async () => {
    const server = cloud('owner', { [`${P}/members/u2`]: () => json(adrError('forbidden', 'forbidden'), 403) });
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    await wrapper.findAll(T('member-role'))[1]!.setValue('viewer');
    await settle();
    expect(wrapper.find(T('member-error')).text()).toBe(
      'You are no longer an owner of this project, or the server couldn’t save the change. Reload to see the current members.',
    );
    expect(wrapper.findAll(T('member'))[1]!.find<HTMLSelectElement>(T('member-role')).element.value).toBe('editor');
  });

  it('remove asks first: Escape and Cancel close, the confirm removes', async () => {
    const server = cloud();
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    const dialog = () => document.querySelector<HTMLElement>(T('remove-dialog'));
    const open = async () => {
      await wrapper.findAll(T('member'))[1]!.find(T('member-remove')).trigger('click');
      await settle();
    };

    await open();
    expect(dialog()!.querySelector('h2')!.textContent).toBe('Remove alex@example.com?');
    expect(dialog()!.querySelector('p')!.textContent!.replace(/\s+/g, ' ').trim()).toBe(
      'They lose access to Game Server right away: its nodes, sources, sinks and standing issues. Invitations they sent for this project are revoked. Their account and other projects stay.',
    );
    expect(document.activeElement).toBe(dialog()!.querySelector(T('remove-cancel')));
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }));
    await settle();
    expect(dialog()).toBeNull();

    await open();
    dialog()!.querySelector<HTMLButtonElement>(T('remove-cancel'))!.click();
    await settle();
    expect(dialog()).toBeNull();
    expect(callsTo(server.fetch, `${P}/members/u2`)).toHaveLength(0);

    await open();
    dialog()!.querySelector<HTMLButtonElement>(T('remove-confirm'))!.click();
    await settle();
    expect(callsTo(server.fetch, `${P}/members/u2`).map((c) => c.init.method)).toEqual(['DELETE']);
    expect(dialog()).toBeNull();
    expect(wrapper.findAll(T('member')).map((r) => r.attributes('data-user'))).toEqual(['u1']);
  });

  it('remove keeps focus in the dialog and returns it: to the trigger, or to the list once removed', async () => {
    const server = cloud();
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    const dialog = () => document.querySelector<HTMLElement>(T('remove-dialog'));
    const trigger = () => wrapper.findAll(T('member'))[1]!.find<HTMLButtonElement>(T('member-remove')).element;
    const tab = (shiftKey = false) => window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Tab', shiftKey, cancelable: true }));

    trigger().click();
    await settle();
    const cancel = dialog()!.querySelector<HTMLElement>(T('remove-cancel'))!;
    const confirm = dialog()!.querySelector<HTMLElement>(T('remove-confirm'))!;
    expect(document.activeElement).toBe(cancel);
    confirm.focus();
    tab();
    expect(document.activeElement).toBe(cancel);
    tab(true);
    expect(document.activeElement).toBe(confirm);
    // Focus moved to the page behind comes back to the dialog.
    wrapper.find<HTMLInputElement>(T('invite-email')).element.focus();
    expect(dialog()!.contains(document.activeElement)).toBe(true);

    cancel.click();
    await settle();
    expect(dialog()).toBeNull();
    expect(document.activeElement).toBe(trigger());

    trigger().click();
    await settle();
    dialog()!.querySelector<HTMLElement>(T('remove-confirm'))!.click();
    await settle();
    expect(document.activeElement).toBe(wrapper.find(T('member-list')).element);
  });

  it('while the removal runs, focus is on the dialog and Esc and Cancel do nothing', async () => {
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    const server = cloud();
    const base = server.fetch.getMockImplementation()!;
    server.fetch.mockImplementation(async (url: string, init?: RequestInit) => {
      if (url.endsWith(`${P}/members/u2`) && method(init) === 'DELETE') await held;
      return base(url, init);
    });
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    const dialog = () => document.querySelector<HTMLElement>(T('remove-dialog'));
    await wrapper.findAll(T('member'))[1]!.find(T('member-remove')).trigger('click');
    await settle();
    dialog()!.querySelector<HTMLElement>(T('remove-confirm'))!.click();
    await settle();
    expect(document.activeElement).toBe(dialog()!.querySelector('.modal'));
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }));
    dialog()!.querySelector<HTMLButtonElement>(T('remove-cancel'))!.click();
    await settle();
    expect(dialog()).not.toBeNull();

    release();
    await settle();
    expect(dialog()).toBeNull();
  });

  it('remove 409: the last owner, said under the list; the dialog closes and the member stays', async () => {
    const server = cloud('owner', { [`${P}/members/u2`]: conflict });
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    await wrapper.findAll(T('member'))[1]!.find(T('member-remove')).trigger('click');
    await settle();
    document.querySelector<HTMLElement>(T('remove-confirm'))!.click();
    await settle();
    expect(document.querySelector(T('remove-dialog'))).toBeNull();
    expect(wrapper.find(T('member-error')).text()).toBe(
      'Game Server needs at least one owner. Make another member owner before you remove this one.',
    );
    expect(wrapper.findAll(T('member'))).toHaveLength(2);
  });

  it('remove 404: the member is already gone', async () => {
    const server = cloud('owner', { [`${P}/members/u2`]: () => json(adrError('not_found', 'not found'), 404) });
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    await wrapper.findAll(T('member'))[1]!.find(T('member-remove')).trigger('click');
    await settle();
    document.querySelector<HTMLElement>(T('remove-confirm'))!.click();
    await settle();
    expect(wrapper.find(T('member-error')).text()).toBe('This member is no longer in the project. Reload to see the current members.');
  });

  it('a 5xx on a role change says nothing changed', async () => {
    const server = cloud('owner', { [`${P}/members/u2`]: () => json(adrError('internal_error', 'down'), 503) });
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    await wrapper.findAll(T('member-role'))[1]!.setValue('viewer');
    await settle();
    expect(wrapper.find(T('member-error')).text()).toBe('The server couldn’t save the change (503). Nothing changed; try again.');
  });

  it('no Remove button anywhere while the account is not loaded', async () => {
    let meCalls = 0;
    const server = cloud('owner', {
      '/api/v1/me': () => (meCalls++ === 0 ? json(adrCloudMe()) : json(adrError('internal_error', 'down'), 503)),
    });
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    expect(meCalls).toBeGreaterThan(1);
    expect(wrapper.findAll(T('member'))).toHaveLength(2);
    expect(wrapper.find(T('member-remove')).exists()).toBe(false);
  });

  it('revoke 404: already gone, so the list refetches without an error', async () => {
    const server = cloud('owner', {
      [`${P}/invitations/inv1`]: () => {
        server.state.pending = [];
        return json(adrError('not_found', 'not found'), 404);
      },
    });
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    await wrapper.find(T('pending-revoke')).trigger('click');
    await settle();
    expect(wrapper.find(T('pending-error')).exists()).toBe(false);
    expect(wrapper.findAll(T('pending'))).toHaveLength(0);
  });

  it('revoke drops the pending invitation', async () => {
    const server = cloud();
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    await wrapper.find(T('pending-revoke')).trigger('click');
    await settle();
    expect(callsTo(server.fetch, `${P}/invitations/inv1`).map((c) => c.init.method)).toEqual(['DELETE']);
    expect(wrapper.findAll(T('pending'))).toHaveLength(0);
    expect(wrapper.find(T('pending-count')).text()).toBe('0');
  });
});

describe('members card, editor or viewer (mockup B2)', () => {
  it('shows roles read-only, no invite controls, and never asks for the pending invitations', async () => {
    const server = cloud('editor');
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    expect(wrapper.findAll(T('member'))).toHaveLength(2);
    expect(wrapper.findAll(T('member-role-ro')).map((r) => r.text())).toEqual(['editor', 'editor']);
    expect(wrapper.find(T('member-role')).exists()).toBe(false);
    expect(wrapper.find(T('member-remove')).exists()).toBe(false);
    expect(wrapper.find(T('invite-form')).exists()).toBe(false);
    expect(wrapper.find(T('owners-only')).text()).toBe('Only owners can invite people and change roles.');
    expect(callsTo(server.fetch, `${P}/invitations`)).toHaveLength(0);
  });

  it('a failed member list shows the query error', async () => {
    const server = cloud('viewer', { [`${P}/members`]: () => json(adrError('internal_error', 'down'), 500) });
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    expect(wrapper.find(T('team-members')).find('[role="alert"]').text()).toContain('Couldn’t load the members');
  });
});

describe('invitation strip (mockup B1)', () => {
  it('lists the invitations with inviter, role and expiry', async () => {
    const server = cloud();
    const { wrapper } = await mountCloud(server.fetch, '/game/dashboard');
    expect(wrapper.find(T('invitations-heading')).text()).toBe('Two invitations for a@example.com');
    const lines = wrapper.findAll(T('invitation-line')).map((l) => l.text().replace(/\s+/g, ' '));
    expect(lines[0]).toMatch(/^You were invited as viewer · expires \d+ \w{3}$/);
    expect(lines[1]).toMatch(/^alex@example.com invited you as editor · expires \d+ \w{3}$/);
    expect(wrapper.find('.inv-f').text()).toBe('Accepting adds you to that project only. Projects never see each other’s data.');
  });

  it('accept: "Joining…", then joined in place with a link; projects refetch', async () => {
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    const server = cloud('owner');
    const accept = server.fetch.getMockImplementation()!;
    server.fetch.mockImplementation(async (url: string, init?: RequestInit) => {
      if (url.endsWith(`${MINE}/r2/accept`)) await held;
      return accept(url, init);
    });
    const { wrapper } = await mountCloud(server.fetch, '/game/dashboard');
    const projectsBefore = callsTo(server.fetch, '/api/v1/projects').length;
    const row = () => wrapper.find('[data-testid="invitation"][data-id="r2"]');

    await row().find(T('invitation-accept')).trigger('click');
    await settle();
    expect(row().find(T('invitation-accept')).text()).toBe('Joining…');
    expect(row().find<HTMLButtonElement>(T('invitation-accept')).element.disabled).toBe(true);
    expect(row().find<HTMLButtonElement>(T('invitation-decline')).element.disabled).toBe(true);

    release();
    await settle();
    expect(row().find(T('invitation-joined')).text().replace(/\s+/g, ' ')).toBe(
      'You joined Lab as editor. It is in your project switcher now. Open Lab',
    );
    expect(row().find(T('invitation-open')).attributes('href')).toBe('/lab/dashboard');
    expect(callsTo(server.fetch, '/api/v1/projects').length).toBeGreaterThan(projectsBefore);
    // The refetch no longer lists r2, but the outcome stays; one is still pending.
    expect(server.state.mine.map((i) => i.id)).toEqual(['r1']);
    expect(wrapper.find(T('invitations-heading')).text()).toBe('One invitation for a@example.com');
    expect(wrapper.find(T('invitation-count')).text()).toBe('1');
  });

  it('decline: says so in place', async () => {
    const server = cloud();
    const { wrapper } = await mountCloud(server.fetch, '/game/dashboard');
    await wrapper.find('[data-testid="invitation"][data-id="r1"]').find(T('invitation-decline')).trigger('click');
    await settle();
    expect(callsTo(server.fetch, `${MINE}/r1/decline`).map((c) => c.init.method)).toEqual(['POST']);
    expect(wrapper.find(T('invitation-declined')).text()).toBe('Invitation to Family NAS declined.');
    expect(document.activeElement).toBe(wrapper.find(T('invitation-declined')).element);
    expect(wrapper.find(T('invitations-heading')).text()).toBe('One invitation for a@example.com');
    expect(wrapper.find(T('invitation-count')).text()).toBe('1');
  });

  it('the buttons name the project', async () => {
    const server = cloud();
    const { wrapper } = await mountCloud(server.fetch, '/game/dashboard');
    const row = wrapper.find('[data-testid="invitation"][data-id="r2"]');
    expect(row.find(T('invitation-accept')).attributes('aria-label')).toBe('Accept the invitation to Lab');
    expect(row.find(T('invitation-decline')).attributes('aria-label')).toBe('Decline the invitation to Lab');
  });

  it('a refetch that lands while accepting keeps the row, so the joined note still shows', async () => {
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    const server = cloud('owner');
    const base = server.fetch.getMockImplementation()!;
    server.fetch.mockImplementation(async (url: string, init?: RequestInit) => {
      if (url.endsWith(`${MINE}/r2/accept`)) {
        // The server has committed; the response is still on its way.
        server.state.mine = server.state.mine.filter((i) => i.id !== 'r2');
        server.state.projects = [...server.state.projects, { id: 'lab', name: 'Lab', role: 'editor' }];
        await held;
        return json({ project_id: 'lab', user_id: 'u1', role: 'editor' });
      }
      return base(url, init);
    });
    const { wrapper } = await mountCloud(server.fetch, '/game/dashboard');
    await wrapper.find('[data-testid="invitation"][data-id="r2"]').find(T('invitation-accept')).trigger('click');
    await settle();
    invalidateQueries();
    await settle();
    expect(wrapper.find('[data-testid="invitation"][data-id="r2"]').exists()).toBe(true);
    release();
    await settle();
    expect(wrapper.find(T('invitation-joined')).exists()).toBe(true);
  });

  it('404: the neutral note, whatever the reason', async () => {
    const server = cloud('owner', { [`${MINE}/r1/accept`]: () => json(adrError('not_found', 'not found'), 404) });
    const { wrapper } = await mountCloud(server.fetch, '/game/dashboard');
    await wrapper.find('[data-testid="invitation"][data-id="r1"]').find(T('invitation-accept')).trigger('click');
    await settle();
    expect(wrapper.find(T('invitation-gone')).text()).toBe(
      'This invitation is no longer available. It may have expired, been revoked or already been used. Ask the project’s owner for a new one.',
    );
  });

  it('5xx: the error under the row, the buttons still usable', async () => {
    const server = cloud('owner', { [`${MINE}/r1/accept`]: () => json(adrError('internal_error', 'down'), 503) });
    const { wrapper } = await mountCloud(server.fetch, '/game/dashboard');
    const row = wrapper.find('[data-testid="invitation"][data-id="r1"]');
    await row.find(T('invitation-accept')).trigger('click');
    await settle();
    expect(row.find(T('invitation-error')).text()).toBe('Couldn’t accept the invitation (503). Nothing changed; try again.');
    expect(row.find<HTMLButtonElement>(T('invitation-accept')).element.disabled).toBe(false);
    expect(row.find<HTMLButtonElement>(T('invitation-decline')).element.disabled).toBe(false);
  });

  it('nothing pending: no strip and no switcher count', async () => {
    const server = cloud();
    server.state.mine = [];
    const { wrapper } = await mountCloud(server.fetch, '/game/dashboard');
    expect(wrapper.find(T('invitations')).exists()).toBe(false);
    expect(wrapper.find(T('invitation-count')).exists()).toBe(false);
  });
});

describe('switcher count', () => {
  it('counts the pending invitations on the sidebar and topbar switchers, with a label', async () => {
    const server = cloud();
    const { wrapper } = await mountCloud(server.fetch, '/game/team');
    const sidebar = wrapper.find('.proj-btn');
    const topbar = wrapper.find('.tb-proj');
    for (const sw of [sidebar, topbar]) {
      expect(sw.find(T('invitation-count')).text()).toBe('2');
      expect(sw.find(T('invitation-count')).attributes('title')).toBe('2 pending invitations');
      expect(sw.find('.sr-only').text()).toBe(', 2 pending invitations');
    }
  });
});

describe('no team requests outside the cloud', () => {
  const TEAM = /\/members|\/invitations/;

  it('fixture mode never calls the team client', async () => {
    const ctx = createFixtureApi();
    const spies = Object.keys(ctx.team).map((k) => vi.spyOn(ctx.team, k as keyof typeof ctx.team));
    const { wrapper, router } = await mountApp('/', ctx);
    const id = router.currentRoute.value.params.projectId as string;
    for (const v of ['dashboard', 'team']) {
      await router.push(`/${id}/${v}`);
      await settle();
    }
    expect(wrapper.find(T('invitations')).exists()).toBe(false);
    expect(wrapper.find(T('invitation-count')).exists()).toBe(false);
    expect(wrapper.find(T('team-members')).exists()).toBe(false);
    for (const s of spies) expect(s).not.toHaveBeenCalled();
    wrapper.unmount();
  });

  it('the relay never requests members or invitations', async () => {
    const server = fakeServer({
      ...signedIn('relay'),
      '/api/v1/projects': json({ projects: [{ id: 'home', name: 'Home', role: 'owner' }] }),
      '/api/v1/projects/home/issues': json({ issues: [] }),
      '/api/v1/projects/home/sources': json({ sources: [] }),
      '/api/v1/projects/home/nodes': json({ nodes: [] }),
    });
    const { wrapper, router } = await mountCloud(server.fetch, '/home/dashboard');
    await router.push('/home/team');
    await settle();
    expect(wrapper.find(T('team-members')).exists()).toBe(false);
    expect(server.urls().filter((u) => TEAM.test(u))).toEqual([]);
  });
});
