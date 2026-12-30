/**
 * Devices (#278, approved mockup docs/mockups/zeroaggro-project-workspace.html): the list and its
 * empty state, Add device with the one-time token, rotating and deleting, who may do that, and a
 * device's page with its sources.
 */
import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { createFixtureApi } from '../src/api/fixture';
import type { ProjectRole } from '../src/api/types';
import { FIRST_EVENT_POLL_MS } from '../src/composables/live';
import { invalidateQueries } from '../src/queries/cache';
import { adrError, adrNeverSeenNode, adrNode, adrProjects, fakeServer, json, signedIn } from './adrFixtures';
import { noContent, track, unmountAll } from './authHarness';
import { mountApp, mountRoot, resetSingletons, settle } from './helpers';
import { fakeProject, lifecycleCloud, mountLifecycle } from './projectHarness';

const T = (id: string) => `[data-testid="${id}"]`;
const AGENTS = '/api/v1/projects/home/agents';
const TOKEN = `za_ag_${'A'.repeat(43)}`;
const TOKEN2 = `za_ag_${'B'.repeat(43)}`;

const has = (w: VueWrapper, id: string) => w.find(T(id)).exists();
const text = (w: VueWrapper, id: string) => w.find(T(id)).text().replace(/\s+/g, ' ');
async function click(w: VueWrapper, id: string) {
  await w.find(T(id)).trigger('click');
  await settle();
}
const demo = async (path: string, ctx = createFixtureApi()) => track(await mountApp(path, ctx));

beforeEach(() => {
  localStorage.clear();
  resetSingletons();
});
afterEach(() => {
  unmountAll();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

type WireNodeBody = ReturnType<typeof adrNode> & { kind?: string; collectors?: unknown[] };

/** A cloud with project "home" whose devices change the way cloud/internal/store changes them. */
function deviceCloud(nodes: WireNodeBody[] = [], role: ProjectRole = 'owner') {
  const server = lifecycleCloud([fakeProject('home', 'Home', { role, mine: role === 'owner', sources: 0, apps: 1 })], { tier: 'free' });
  const state = { nodes, issued: 0 };
  Object.assign(server.state.override, {
    'GET /api/v1/projects/home/nodes': () => json({ nodes: state.nodes }),
    [`POST ${AGENTS}`]: (_u: string, init: RequestInit) => {
      const { name, kind } = JSON.parse(String(init.body)) as { name: string; kind: string };
      const id = `ag_${++state.issued}`;
      state.nodes = [...state.nodes, { ...adrNeverSeenNode(), id, name, kind } as WireNodeBody];
      return json({ agent: { id, name, kind, status: 'pending', last_seen_at: null }, token: TOKEN }, 201);
    },
    [`POST ${AGENTS}/nas-01/rotate-token`]: () => json({ token: TOKEN2 }),
    [`DELETE ${AGENTS}/nas-01`]: () => {
      state.nodes = state.nodes.filter((n) => n.id !== 'nas-01');
      return noContent();
    },
  });
  return { ...server, devices: state };
}

/** Lets the 5 s poll of an open token drawer run once. */
async function poll() {
  vi.advanceTimersByTime(FIRST_EVENT_POLL_MS);
  await settle();
}
const fakeTimers = () => vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'], now: Date.parse('2026-12-11T14:00:00Z') });

/* ───────── The list ───────── */

describe('Devices list', () => {
  it('shows every device with its kind, liveness, quick bars or collectors, and open issues', async () => {
    const { wrapper } = await demo('/home/devices');
    expect(wrapper.findAll('.dv').map((r) => [r.find('b').text(), r.find(T('role-badge')).text()])).toEqual([
      ['nas-01', 'Agent'], ['pve-01', 'Agent'], ['home-relay', 'Relay'], ['relay-updater', 'Agent'],
    ]);
    const nas = wrapper.find(T('device-nas-01'));
    expect(nas.text().replace(/\s+/g, ' ')).toMatch(/CPU 9%.*RAM 61%.*Disk 84%/);
    expect(nas.find('.mt-disk .meter').classes()).toContain('warn');
    expect(nas.find(T('device-issues')).text()).toBe('1 open issue');
    expect(nas.find('.dv-hb [data-tone]').attributes('data-tone')).toBe('ok');
    const relay = wrapper.find(T('device-home-relay'));
    expect(relay.find(T('collector-line')).text()).toBe('3 / 3 collectors ok · IMAP 1 · Home Assistant 1 · LAN ping 1');
    expect(relay.find('.mt').exists()).toBe(false);
    expect(text(wrapper, 'count-devices')).toBe('4');
  });

  it('opens a device, and comes back', async () => {
    const { wrapper, router } = await demo('/home/devices');
    await click(wrapper, 'device-nas-01');
    expect(router.currentRoute.value.fullPath).toBe('/home/devices/nas-01');
    expect(wrapper.find('.nav-i.on').text()).toContain('Devices');
    await click(wrapper, 'back-to-devices');
    expect(router.currentRoute.value.fullPath).toBe('/home/devices');
  });

  it('keeps the sources no device collects in sight, but not the relay-local ones on the Cloud', async () => {
    const { wrapper } = await demo('/home/devices');
    const ids = wrapper.findAll(`${T('project-sources')} li`).map((l) => l.attributes('data-testid'));
    expect(ids).toEqual(['source-src_gh_homewarden', 'source-src_restic', 'source-src_http_cloud']);
    expect(has(wrapper, 'local-sources')).toBe(false);
  });

  it('says how many devices the plan allows', async () => {
    const { wrapper } = await mountLifecycle(deviceCloud([adrNode()]), '/home/devices');
    expect(text(wrapper, 'device-count')).toBe('1 of 10 devices on Free');
    expect(wrapper.find('.vh p').text()).toBe('Servers, VPSs and relays that report to this project. 1 of 10 devices on Free.');
  });

  it('an empty project offers Add device in place of the list', async () => {
    const { wrapper } = await mountLifecycle(deviceCloud(), '/home/devices');
    expect(text(wrapper, 'no-devices')).toContain('No devices yet');
    expect(wrapper.findAll(T('add-device'))).toHaveLength(1);
    await click(wrapper, 'add-device');
    expect(has(wrapper, 'add-device-drawer')).toBe(true);
  });
});

/* ───────── Add device ───────── */

describe('Add device', () => {
  it('creates an agent, shows its token once with agent.yaml, and turns to Connected', async () => {
    fakeTimers();
    const server = deviceCloud();
    const { wrapper, router } = await mountLifecycle(server, '/home/devices');
    await click(wrapper, 'add-device');
    expect(wrapper.find(T('kind-agent')).attributes('aria-checked')).toBe('true');
    const starter = wrapper.get<HTMLInputElement>(T('starter-card'));
    expect(starter.element.checked).toBe(true);
    expect(starter.attributes('aria-describedby')).toBe(wrapper.get(T('starter-card-hint')).attributes('id'));
    expect(text(wrapper, 'starter-card-hint')).toBe('Adds Fleet Health (if missing) and a CPU & RAM chart on first check-in.');

    await click(wrapper, 'create-device');
    await wrapper.find(`${T('add-device-drawer')} form`).trigger('submit');
    expect(text(wrapper, 'device-name-error')).toBe('Enter a name for the device.');
    expect(server.sent('POST', AGENTS)).toEqual([]);

    await wrapper.find(T('device-name')).setValue(' vps-prod-01 ');
    await wrapper.find(`${T('add-device-drawer')} form`).trigger('submit');
    await settle();
    expect(server.sent('POST', AGENTS)).toEqual([{ name: 'vps-prod-01', kind: 'agent', add_starter_card: true }]);
    expect(localStorage.getItem('zeroaggro.starterCard')).toBeNull();
    expect(has(wrapper, 'add-device-drawer')).toBe(false);

    expect(text(wrapper, 'device-token')).toBe(TOKEN);
    expect(text(wrapper, 'token-drawer')).toContain('Shown once.');
    expect(text(wrapper, 'setup-code')).toContain(`primary_token: "${TOKEN}"`);
    expect(text(wrapper, 'setup-code')).toContain('hostname: vps-prod-01');
    const guide = wrapper.find(T('setup-guide'));
    expect(guide.attributes()).toMatchObject({ href: 'https://zeroaggro.com/docs/agent', target: '_blank', rel: 'noopener noreferrer' });
    await click(wrapper, 'setup-linux');
    expect(text(wrapper, 'setup-code')).toContain('SHA256SUMS | sha256sum -c -');
    expect(text(wrapper, 'setup-code')).toContain('systemctl enable --now zeroaggro-agent');
    await click(wrapper, 'setup-windows');
    expect(text(wrapper, 'setup-code')).toContain('sc.exe start zeroaggro-agent');

    // Waits for the device, not for just any answer.
    await poll();
    expect(text(wrapper, 'heartbeat-wait')).toContain('Waiting for first heartbeat…');
    server.devices.nodes = server.devices.nodes.map((n) => ({ ...n, status: 'ok', last_seen_at: '2026-12-11T14:00:04Z', interval_sec: 30 }));
    await poll();
    expect(text(wrapper, 'heartbeat-wait')).toContain('Connected');
    expect(text(wrapper, 'heartbeat-wait')).toContain('vps-prod-01 is reporting.');

    await click(wrapper, 'open-device');
    expect(router.currentRoute.value.fullPath).toBe('/home/devices/ag_1');
    expect(document.body.innerHTML).not.toContain(TOKEN);
  });

  it('creates a home relay with relay.json and a token file', async () => {
    const server = deviceCloud();
    const { wrapper } = await mountLifecycle(server, '/home/devices');
    await click(wrapper, 'add-device');
    await wrapper.find(T('kind-agent')).trigger('keydown', { key: 'ArrowDown' });
    await settle();
    expect(wrapper.find(T('kind-relay')).attributes('aria-checked')).toBe('true');
    expect(text(wrapper, 'starter-card-hint')).toBe('Adds Fleet Health if missing.');
    await wrapper.find(T('device-name')).setValue('home-relay-01');
    await wrapper.find(`${T('add-device-drawer')} form`).trigger('submit');
    await settle();
    expect(server.sent('POST', AGENTS)).toEqual([{ name: 'home-relay-01', kind: 'relay', add_starter_card: true }]);
    expect(wrapper.findAll(`${T('token-drawer')} [role="tab"]`).map((t) => t.text())).toEqual(['relay.json', 'Token file']);
    expect(text(wrapper, 'setup-code')).toContain('"token_file": "/etc/zeroaggro/cloud-token"');
    expect(text(wrapper, 'setup-code')).not.toContain(TOKEN);
    expect(wrapper.find(T('setup-guide')).attributes('href')).toBe('https://zeroaggro.com/docs/relay');
    await click(wrapper, 'setup-linux');
    expect(text(wrapper, 'setup-code')).toContain('/etc/zeroaggro/cloud-token');
    expect(text(wrapper, 'setup-code')).not.toContain(TOKEN);
  });

  it.each(['viewer', 'relay'])('drops the option and its field if board access changes to %s while open', async (mode) => {
    const ctx = createFixtureApi();
    const create = vi.spyOn(ctx.agents, 'createAgent').mockRejectedValue(new Error('Access changed'));
    const { wrapper } = await demo('/home/devices', ctx);
    await click(wrapper, 'add-device');
    expect(has(wrapper, 'starter-card')).toBe(true);
    if (mode === 'relay') ctx.demo!.setConnectionMode('relay');
    else {
      const projects = await ctx.client.listProjects();
      vi.spyOn(ctx.client, 'listProjects').mockResolvedValue(projects.map((p) => ({ ...p, role: 'viewer' as const })));
    }
    invalidateQueries();
    await settle();
    expect(has(wrapper, 'starter-card')).toBe(false);
    await wrapper.get(T('device-name')).setValue('host');
    await wrapper.get(`${T('add-device-drawer')} form`).trigger('submit');
    await settle();
    expect(create.mock.calls).toEqual([['home', { name: 'host', kind: 'agent' }]]);
  });

  it('keeps an unticked choice for this submission even with storage blocked', async () => {
    const server = deviceCloud();
    const { wrapper } = await mountLifecycle(server, '/home/devices');
    const blocked = () => { throw new Error('Storage blocked'); };
    vi.stubGlobal('localStorage', { getItem: blocked, setItem: blocked });
    await click(wrapper, 'add-device');
    const starter = wrapper.get<HTMLInputElement>(T('starter-card'));
    expect(starter.element.checked).toBe(true);
    await starter.setValue(false);
    await wrapper.get(T('device-name')).setValue('private');
    await wrapper.get(`${T('add-device-drawer')} form`).trigger('submit');
    await settle();
    expect(server.sent('POST', AGENTS)).toEqual([{ name: 'private', kind: 'agent' }]);
  });

  it('copies the token, keeps it through a scrim click and forgets it when done', async () => {
    const write = vi.spyOn(navigator.clipboard, 'writeText').mockResolvedValue();
    const { wrapper } = await mountLifecycle(deviceCloud(), '/home/devices');
    await click(wrapper, 'add-device');
    await wrapper.find(T('device-name')).setValue('a');
    await wrapper.find(`${T('add-device-drawer')} form`).trigger('submit');
    await settle();
    // A second Enter after Create must not close the only view of the token.
    expect(document.activeElement).toBe(wrapper.find(T('copy-token')).element);
    await click(wrapper, 'copy-token');
    expect(write).toHaveBeenCalledWith(TOKEN);
    await click(wrapper, 'drawer-scrim');
    expect(has(wrapper, 'token-drawer')).toBe(true);
    await click(wrapper, 'token-done');
    expect(has(wrapper, 'token-drawer')).toBe(false);
    expect(document.body.innerHTML).not.toContain(TOKEN);
    for (const store of [localStorage, sessionStorage]) expect(JSON.stringify({ ...store })).not.toContain('za_ag_');
    // The device is listed, waiting.
    expect(text(wrapper, 'device-ag_1')).toContain('Waiting for first heartbeat…');
  });

  it('a project switch closes the drawer and forgets the token', async () => {
    const { wrapper, router } = await demo('/game/devices');
    await click(wrapper, 'add-device');
    await wrapper.find(T('device-name')).setValue('eu-3');
    await wrapper.find(`${T('add-device-drawer')} form`).trigger('submit');
    await settle();
    const token = text(wrapper, 'device-token');
    for (const path of ['/home/devices', '/game/devices']) {
      await router.push(path);
      await settle();
      expect(has(wrapper, 'token-drawer')).toBe(false);
      expect(document.body.innerHTML).not.toContain(token);
    }
  });

  it('stops asking for the heartbeat once the drawer is closed', async () => {
    fakeTimers();
    const server = deviceCloud();
    const { wrapper } = await mountLifecycle(server, '/home/devices');
    await click(wrapper, 'add-device');
    await wrapper.find(T('device-name')).setValue('a');
    await wrapper.find(`${T('add-device-drawer')} form`).trigger('submit');
    await settle();
    const asked = () => server.urls().filter((u) => u.endsWith('/nodes')).length;
    const before = asked();
    await poll();
    expect(asked()).toBe(before + 1);
    await click(wrapper, 'token-done');
    const closed = asked();
    await poll();
    expect(asked()).toBe(closed);
  });

  it('shows the plan limit and keeps what was typed', async () => {
    const server = deviceCloud([adrNode()]);
    server.state.override[`POST ${AGENTS}`] = () => json(adrError('plan_limit_exceeded', 'Your plan allows 1 agents per project'), 403);
    const { wrapper } = await mountLifecycle(server, '/home/devices');
    await click(wrapper, 'add-device');
    await wrapper.find(T('device-name')).setValue('second');
    await wrapper.find(`${T('add-device-drawer')} form`).trigger('submit');
    await settle();
    expect(text(wrapper, 'add-device-error')).toContain('Your plan allows 1 agents per project. Delete a device you no longer need');
    expect(wrapper.find<HTMLInputElement>(T('device-name')).element.value).toBe('second');
  });

  it('the demo can play the first heartbeat', async () => {
    const { wrapper } = await demo('/game/devices');
    await click(wrapper, 'add-device');
    await wrapper.find(T('device-name')).setValue('eu-3');
    await wrapper.find(`${T('add-device-drawer')} form`).trigger('submit');
    await settle();
    expect(text(wrapper, 'device-token')).toMatch(/^za_ag_/);
    await click(wrapper, 'simulate-heartbeat');
    await vi.waitFor(() => expect(text(wrapper, 'heartbeat-wait')).toContain('Connected'));
    await click(wrapper, 'open-device');
    expect(wrapper.find('h1').text()).toContain('eu-3');
    expect(wrapper.find(T('device-live')).attributes('data-tone')).toBe('ok');
  });
});

/* ───────── Rotate and delete ───────── */

describe('Manage token', () => {
  const manage = async (w: VueWrapper, what: 'rotate' | 'delete') => {
    await click(w, 'manage-device');
    await click(w, `menu-${what}`);
  };

  it('rotates after a confirmation; only a heartbeat after the rotation counts as Connected', async () => {
    fakeTimers();
    const server = deviceCloud([adrNode()]);
    const { wrapper } = await mountLifecycle(server, '/home/devices/nas-01');
    await manage(wrapper, 'rotate');
    expect(text(wrapper, 'device-rotate-dialog')).toContain('The current token stops working right away');
    await click(wrapper, 'confirm-cancel');
    expect(server.sent('POST', `${AGENTS}/nas-01/rotate-token`)).toHaveLength(0);

    await manage(wrapper, 'rotate');
    await click(wrapper, 'confirm-ok');
    expect(server.sent('POST', `${AGENTS}/nas-01/rotate-token`)).toHaveLength(1);
    expect(text(wrapper, 'token-drawer')).toContain('Token rotated');
    expect(has(wrapper, 'setup-guide')).toBe(false);
    expect(text(wrapper, 'device-token')).toBe(TOKEN2);
    expect(text(wrapper, 'setup-code')).toBe(`primary_token: "${TOKEN2}"`);
    await click(wrapper, 'setup-linux');
    expect(text(wrapper, 'setup-code')).toContain('systemctl restart zeroaggro-agent');
    await poll();
    expect(text(wrapper, 'heartbeat-wait')).toContain('The old token no longer works.');
    server.devices.nodes = [{ ...adrNode(), last_seen_at: '2026-12-11T14:00:20Z' }];
    await poll();
    expect(text(wrapper, 'heartbeat-wait')).toContain('New heartbeat received.');
    await click(wrapper, 'token-done');
    expect(document.body.innerHTML).not.toContain(TOKEN2);
  });

  it('a rotated relay gets its token file and a restart, not a relay.json', async () => {
    const { wrapper } = await mountLifecycle(deviceCloud([{ ...adrNode(), kind: 'relay' }]), '/home/devices/nas-01');
    await manage(wrapper, 'rotate');
    await click(wrapper, 'confirm-ok');
    expect(wrapper.findAll(`${T('token-drawer')} [role="tab"]`).map((t) => t.text())).toEqual(['Token file', 'Linux', 'Windows']);
    expect(text(wrapper, 'setup-code')).toBe(TOKEN2);
    expect(text(wrapper, 'token-drawer')).toContain('relay.json itself stays as it is.');
    await click(wrapper, 'setup-windows');
    expect(text(wrapper, 'setup-code')).toContain('service start');
  });

  it('keeps the dialog with the reason when a rotation fails', async () => {
    const server = deviceCloud([adrNode()]);
    server.state.override[`POST ${AGENTS}/nas-01/rotate-token`] = () => json(adrError('forbidden', 'no'), 403);
    const { wrapper } = await mountLifecycle(server, '/home/devices/nas-01');
    await manage(wrapper, 'rotate');
    await click(wrapper, 'confirm-ok');
    expect(text(wrapper, 'device-rotate-dialog')).toContain('Only owners and editors can change devices.');
    expect(has(wrapper, 'token-drawer')).toBe(false);
  });

  it('deletes after a confirmation and returns to the list', async () => {
    const server = deviceCloud([adrNode()]);
    const { wrapper, router } = await mountLifecycle(server, '/home/devices/nas-01');
    await manage(wrapper, 'delete');
    expect(text(wrapper, 'device-delete-dialog')).toContain('This cannot be undone.');
    await click(wrapper, 'confirm-ok');
    expect(server.sent('DELETE', `${AGENTS}/nas-01`)).toHaveLength(1);
    await vi.waitFor(() => expect(router.currentRoute.value.fullPath).toBe('/home/devices'));
    expect(text(wrapper, 'toast')).toBe('NAS was deleted.');
    await vi.waitFor(() => expect(has(wrapper, 'no-devices')).toBe(true));
    // Nothing asked for the deleted device again.
    expect(has(wrapper, 'refresh-error')).toBe(false);
  });

  it('Team & Settings adds, rotates and deletes from the token card', async () => {
    const server = deviceCloud([adrNode()]);
    const { wrapper } = await mountLifecycle(server, '/home/team');
    await click(wrapper, 'rotate-nas-01');
    await click(wrapper, 'confirm-ok');
    expect(text(wrapper, 'device-token')).toBe(TOKEN2);
    await click(wrapper, 'token-done');
    await wrapper.find(`${T('agent-tokens')} ${T('add-device')}`).trigger('click');
    await settle();
    expect(has(wrapper, 'add-device-drawer')).toBe(true);
    await click(wrapper, 'drawer-close');
    await click(wrapper, 'delete-nas-01');
    await click(wrapper, 'confirm-ok');
    await vi.waitFor(() => expect(has(wrapper, 'token-nas-01')).toBe(false));
    expect(text(wrapper, 'no-tokens')).toContain('No devices yet.');
  });
});

/* ───────── Who may change devices ───────── */

describe('device permissions', () => {
  const nothingToManage = (w: VueWrapper) => {
    for (const id of ['add-device', 'starter-card', 'manage-device', 'rotate-nas-01', 'delete-nas-01']) expect(has(w, id), id).toBe(false);
  };

  it('an editor may add and manage', async () => {
    const { wrapper, router } = await mountLifecycle(deviceCloud([adrNode()], 'editor'), '/home/devices');
    expect(has(wrapper, 'add-device')).toBe(true);
    await router.push('/home/devices/nas-01');
    await settle();
    expect(has(wrapper, 'manage-device')).toBe(true);
  });

  it('a viewer sees the devices and changes nothing', async () => {
    const server = deviceCloud([adrNode()], 'viewer');
    const { wrapper, router } = await mountLifecycle(server, '/home/devices');
    for (const path of ['/home/devices', '/home/devices/nas-01', '/home/team']) {
      await router.push(path);
      await settle();
      expect(wrapper.text()).toContain('NAS');
      nothingToManage(wrapper);
    }
    expect(server.sent('POST', AGENTS)).toEqual([]);
  });

  it('a viewer of an empty project is told whom to ask', async () => {
    const { wrapper } = await mountLifecycle(deviceCloud([], 'viewer'), '/home/devices');
    expect(text(wrapper, 'no-devices')).toContain('Ask an owner or editor');
    nothingToManage(wrapper);
  });

  it('a relay declares its devices in relay.json: no token actions anywhere', async () => {
    const server = fakeServer({
      ...signedIn('relay'),
      '/api/v1/projects': adrProjects(),
      '/api/v1/projects/home/issues': { issues: [] },
      '/api/v1/projects/home/nodes': { nodes: [adrNode()] },
      '/api/v1/projects/home/sources': { sources: [{ id: 'imap/privacy', agent_id: null, enabled: true, receiver_owned: false, created_at: '2026-12-10T08:00:00Z', runs_on: 'relay' }] },
      '/api/v1/projects/home/sinks': [],
    });
    const { wrapper, router } = track(await mountRoot('/home/devices', await buildApi({ mode: 'http', fetch: server.fetch })));
    await vi.waitFor(() => expect(has(wrapper, 'device-nas-01')).toBe(true));
    expect(text(wrapper, 'relay-devices-note')).toContain('declared on the relay');
    nothingToManage(wrapper);
    for (const path of ['/home/devices/nas-01', '/home/team']) {
      await router.push(path);
      await settle();
      nothingToManage(wrapper);
    }
    expect(server.urls().some((u) => u.includes('/agents'))).toBe(false);
  });

  it('the demo’s LAN mode hides them too and shows the relay’s local sources', async () => {
    const ctx = createFixtureApi();
    ctx.demo!.setConnectionMode('relay');
    const { wrapper, router } = await demo('/home/devices', ctx);
    nothingToManage(wrapper);
    expect(wrapper.findAll(`${T('local-sources')} li`)).toHaveLength(3);
    expect(text(wrapper, 'local-sources')).toContain('Local');
    await router.push('/home/devices/home-relay');
    await settle();
    nothingToManage(wrapper);
    expect(wrapper.findAll(`${T('relay-local-sources')} li`)).toHaveLength(3);
  });
});

/* ───────── One device ───────── */

describe('Device page', () => {
  it('an agent: metrics, disks, folders and its own sources', async () => {
    const { wrapper } = await demo('/game/devices/eu-1');
    expect(wrapper.find('h1').text()).toContain('eu-1');
    expect(text(wrapper, 'role-badge')).toBe('Agent');
    expect(text(wrapper, 'device-live')).toMatch(/^Healthy · heartbeat .* ago · every 15 s$/);
    expect(has(wrapper, 'zoom-chart')).toBe(true);
    expect(wrapper.text()).toContain('/srv/game/backups');
    const rows = wrapper.findAll(`${T('device-sources')} li`);
    expect(rows.map((r) => r.attributes('data-testid'))).toEqual(['source-src_eu1_json', 'source-src_eu1_sys']);
    const json1 = rows[0]!.text().replace(/\s+/g, ' ');
    expect(json1).toContain('127.0.0.1 allowlist');
    expect(rows[0]!.find('.tag').text()).toBe('game');
    expect(rows[0]!.find('.s-int').text()).toContain('15');
    expect(rows[0]!.find('.s-open').text()).toBe('2 open');
    expect(rows[1]!.find('.s-open').text()).toBe('clear');
    expect(rows[1]!.text()).not.toContain('allowlist');
  });

  it('a relay on the Cloud: its heartbeat and counts per kind, and no local source', async () => {
    const { wrapper } = await demo('/home/devices/home-relay');
    expect(text(wrapper, 'role-badge')).toBe('Relay');
    expect(text(wrapper, 'relay-heartbeat')).toContain('Relay → Cloud heartbeat');
    expect(text(wrapper, 'collector-imap')).toContain('1 total · 1 ok · 0 failing');
    expect(text(wrapper, 'relay-privacy')).toContain('never reach the Cloud');
    expect(has(wrapper, 'relay-local-sources')).toBe(false);
    expect(wrapper.text()).not.toContain('privacy@');
    expect(has(wrapper, 'zoom-chart')).toBe(false);
  });

  it('a device that never reported waits, in words for its kind', async () => {
    const { wrapper } = await mountLifecycle(deviceCloud([{ ...adrNeverSeenNode(), kind: 'relay' } as unknown as WireNodeBody]), '/home/devices/new-01');
    expect(text(wrapper, 'device-waiting')).toContain('Waiting for the first heartbeat');
    expect(text(wrapper, 'device-waiting')).toContain('relay.json');
    expect(wrapper.find(T('device-live')).attributes('data-tone')).toBe('pend');
  });

  it('an unknown device says so and leads back', async () => {
    const { wrapper } = await demo('/home/devices/eu-1');
    expect(text(wrapper, 'device-missing')).toContain('This device is not in Personal · Home');
  });
});
