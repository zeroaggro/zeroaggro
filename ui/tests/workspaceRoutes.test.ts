/** The project workspace's addresses (#278): project-less and pre-#278 ones keep working, and the Apps list. */
import { mount } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createMemoryHistory } from 'vue-router';
import App from '../src/App.vue';
import { createFixtureApi } from '../src/api/fixture';
import { API_KEY } from '../src/composables/useApi';
import { createAppRouter } from '../src/router';
import { json } from './adrFixtures';
import { cloudServer, EMPTY_OVERVIEW, mountCloud, unmountView, wireApp, wireLive } from './analyticsHarness';
import { track, unmountAll } from './authHarness';
import { mountApp, resetSingletons, settle } from './helpers';
import { deferred, fakeProject, lifecycleCloud, mountLifecycle } from './projectHarness';

const T = (id: string) => `[data-testid="${id}"]`;
const demo = async (path: string) => track(await mountApp(path, createFixtureApi()));

beforeEach(() => {
  localStorage.clear();
  resetSingletons();
});
afterEach(() => {
  unmountAll();
  unmountView();
});

describe('workspace addresses', () => {
  it.each([
    ['/', '/home/dashboard'],
    ['/dashboard', '/home/dashboard'],
    ['/devices', '/home/devices'],
    ['/devices/nas-01', '/home/devices/nas-01'],
    ['/apps', '/home/apps'],
    ['/sinks', '/home/sinks'],
    ['/team', '/home/team'],
    // Before #278.
    ['/overview', '/home/dashboard'],
    ['/nodes', '/home/devices'],
    ['/sources', '/home/devices'],
    ['/analytics', '/home/apps'],
    ['/game/overview', '/game/dashboard'],
    ['/game/nodes', '/game/devices'],
    ['/game/sources', '/game/devices'],
    ['/game/analytics', '/game/apps'],
    ['/game', '/game/dashboard'],
    ['/no/such/page', '/home/dashboard'],
  ])('%s opens %s', async (from, to) => {
    const { router } = await demo(from);
    await vi.waitFor(() => expect(router.currentRoute.value.fullPath).toBe(to));
  });

  it.each([['/game/sinks'], ['/game/devices/eu-1'], ['/account/sinks']])('%s survives projects that load before its own code', async (path) => {
    // As main.ts mounts it: the first navigation is still loading its view.
    const history = createMemoryHistory();
    history.replace(path);
    const router = createAppRouter(history);
    const chunk = deferred();
    router.beforeEach(() => chunk.promise.then(() => true));
    const ctx = createFixtureApi();
    const list = ctx.client.listProjects.bind(ctx.client);
    ctx.client.listProjects = async () => [...(await list()), { ...(await list())[0]!, id: 'account' }];
    const wrapper = mount(App, { attachTo: document.body, global: { plugins: [router], provide: { [API_KEY as symbol]: ctx } } });
    track({ wrapper, router, ctx });
    await settle();
    chunk.resolve(new Response());
    await settle();
    await vi.waitFor(() => expect(router.currentRoute.value.fullPath).toBe(path));
  });

  it('a project-less address keeps the project that is open', async () => {
    const { router } = await demo('/game/dashboard');
    await router.push('/devices');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/game/devices');
    await router.push('/apps/app_demo');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/game/apps/app_demo');
  });

  it('a project whose ID is a view’s name keeps its own addresses', async () => {
    const { router } = await mountLifecycle(lifecycleCloud([fakeProject('home', 'Home'), fakeProject('devices', 'Lab')]), '/devices/sinks');
    expect(router.currentRoute.value).toMatchObject({ name: 'sinks', params: { projectId: 'devices' } });
  });

  it('an unknown project’s device leads to the list of a known one', async () => {
    const { router } = await demo('/gone/devices/nas-01');
    expect(router.currentRoute.value.fullPath).toBe('/home/devices');
  });

  it('counts devices and apps in the nav', async () => {
    const { wrapper } = await demo('/game/dashboard');
    expect(wrapper.find(T('count-devices')).text()).toBe('2');
    expect(wrapper.find(T('count-apps')).text()).toBe('2');
    expect(wrapper.find(T('count-dashboard')).text()).toBe('2');
  });
});

describe('Apps list', () => {
  it('remembers the last starter card choice across reopen and across both forms', async () => {
    localStorage.setItem('zeroaggro.starterCard', 'unreadable');
    const { wrapper, router } = await demo('/home/devices');
    const option = () => wrapper.get<HTMLInputElement>(T('starter-card'));
    await wrapper.get(T('add-device')).trigger('click');
    expect(option().element.checked).toBe(true);
    expect(localStorage.getItem('zeroaggro.starterCard')).toBe('unreadable');
    await option().setValue(false);
    await wrapper.get(T('drawer-close')).trigger('click');
    await wrapper.get(T('add-device')).trigger('click');
    expect(option().element.checked).toBe(false);
    await wrapper.get(T('drawer-close')).trigger('click');

    await router.push('/home/apps');
    await settle();
    await wrapper.get(T('add-app')).trigger('click');
    expect(option().element.checked).toBe(false);
    await option().setValue(true);
    expect(localStorage.getItem('zeroaggro.starterCard')).toBe('true');
  });

  it('shows every app and opens one, and comes back', async () => {
    const { wrapper, router } = await demo('/game/apps');
    expect(wrapper.findAll(`${T('app-grid')} a`).map((a) => a.attributes('href'))).toEqual(['/game/apps/app_starfall', '/game/apps/app_demo']);
    const card = wrapper.find(T('app-app_starfall'));
    await vi.waitFor(() => expect(card.find(T('app-sessions')).text()).toMatch(/\d/));
    await vi.waitFor(() => expect(card.find(T('app-live')).text()).toMatch(/\d/));
    expect(card.text()).toContain('za_pub_•');
    await card.trigger('click');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/game/apps/app_starfall');
    for (const t of ['overview', 'board', 'levels', 'events']) expect(wrapper.find(T(`tab-${t}`)).exists(), t).toBe(true);
    expect(wrapper.find(T('open-keys')).text()).toContain('SDK & Key');
    expect(wrapper.find('.nav-i.on').text()).toContain('Apps');
    await wrapper.find(T('back-to-apps')).trigger('click');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/game/apps');
  });

  it('?setup opens the form for a new app once', async () => {
    const { wrapper, router } = await demo('/game/apps?setup=app');
    expect(wrapper.find(T('create-form')).exists()).toBe(true);
    expect(router.currentRoute.value.fullPath).toBe('/game/apps');
  });

  it('shows live and 30-day sessions from the cloud, and a new app as waiting', async () => {
    const base = '/api/v1/projects/home/analytics/apps';
    const server = cloudServer({
      apps: [wireApp(), wireApp({ id: 'app_new', name: 'Fresh', created_at: new Date().toISOString() })],
      routes: {
        [`${base}/app_s1/board/live`]: wireLive(),
        [`${base}/app_new/overview`]: () => json(EMPTY_OVERVIEW),
        [`${base}/app_new/trend`]: { days: [] },
      },
    });
    const { wrapper } = await mountCloud(server.fetch, '/home/apps');
    await vi.waitFor(() => expect(wrapper.find(`${T('app-app_s1')} ${T('app-live')}`).text()).toBe('12'));
    await vi.waitFor(() => expect(wrapper.find(`${T('app-app_new')} ${T('app-quiet')}`).text()).toBe('Waiting for the first event…'));
  });

  it('a viewer opens apps but adds none', async () => {
    const { wrapper } = await mountCloud(cloudServer({ role: 'viewer' }).fetch, '/home/apps');
    await vi.waitFor(() => expect(wrapper.find(T('app-app_s1')).exists()).toBe(true));
    expect(wrapper.find(T('add-app')).exists()).toBe(false);
  });

  it('an unknown app says so and leads back', async () => {
    const { wrapper } = await demo('/game/apps/app_gone');
    expect(wrapper.find(T('app-missing')).exists()).toBe(true);
    expect(wrapper.find(T('app-switch')).exists()).toBe(false);
  });

  it('deleting the open app returns to the list', async () => {
    const { wrapper, router } = await demo('/game/apps/app_demo');
    await wrapper.find(T('open-keys')).trigger('click');
    await settle();
    await wrapper.find(T('delete-app_demo')).trigger('click');
    await settle();
    await wrapper.find(T('confirm-ack')).trigger('click');
    await wrapper.find(T('confirm-ok')).trigger('click');
    await settle();
    await vi.waitFor(() => expect(router.currentRoute.value.fullPath).toBe('/game/apps'));
    expect(wrapper.find(T('app-app_demo')).exists()).toBe(false);
    // Nothing asked for the deleted app again.
    expect(wrapper.find(T('refresh-error')).exists()).toBe(false);
  });
});
