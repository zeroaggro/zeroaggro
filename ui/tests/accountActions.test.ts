import type { VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { buildApi } from '../src/api';
import { AccountDeletionConflict, createAuthClient, dispositionFilename } from '../src/api/auth';
import { ApiError } from '../src/api/errors';
import { EXPORT_TIMEOUT_MS, REQUEST_TIMEOUT_MS, type FetchLike } from '../src/api/http';
import { REVOKE_DELAY_MS } from '../src/composables/useAccountExport';
import { mapDeletionPreview } from '../src/api/map';
import { isWireAccountDeletionPreview, isWireDeleteAccountConflict } from '../src/api/wire';
import {
  confirmEmailMatches,
  deleteButtonLabel,
  describeDeleteError,
  describeExportError,
  exportFallbackName,
  sharedMemberCount,
} from '../src/domain/account';
import {
  adrCloudMe,
  adrDeleteConflict,
  adrDeletionPreview,
  adrError,
  adrProjects,
  adrSharedProject,
  adrSources,
  fakeServer,
  json,
  signedIn,
} from './adrFixtures';
import { mountRoot, resetSingletons, settle } from './helpers';

const NOW = Date.UTC(2026, 11, 12, 10, 0, 0);
const EXPORT_NAME = 'zeroaggro-export-2026-12-12.json';

type Handler = (url: string, init?: RequestInit) => Response | Promise<Response>;

const noContent = () => new Response(null, { status: 204 });
const errorJson = (status: number, code: string, message: string, field?: string, retryAfter?: string) =>
  new Response(JSON.stringify(adrError(code, message, field)), {
    status,
    headers: { 'Content-Type': 'application/json', ...(retryAfter ? { 'Retry-After': retryAfter } : {}) },
  });
const exportOk = (disposition: string | null = `attachment; filename="${EXPORT_NAME}"`) =>
  new Response(JSON.stringify({ export_version: 1 }), {
    status: 200,
    headers: { 'Content-Type': 'application/json', ...(disposition ? { 'Content-Disposition': disposition } : {}) },
  });

/** A signed-in cloud with the Account page's routes; `me` answers DELETE /api/v1/me. */
function cloud(opts: { exportRoute?: Handler; deletion?: Handler | unknown; del?: Handler } = {}) {
  const me: Handler = (_url, init) => (init?.method === 'DELETE' ? (opts.del ?? noContent)(_url, init) : json(adrCloudMe()));
  return fakeServer({
    ...signedIn('cloud'),
    '/api/v1/me': me,
    '/api/v1/projects': adrProjects(),
    '/api/v1/projects/home/issues': json({ issues: [] }),
    '/api/v1/projects/home/sources': adrSources(),
    '/api/v1/me/export': opts.exportRoute ?? (() => exportOk()),
    '/api/v1/me/deletion': opts.deletion ?? adrDeletionPreview(),
  });
}

let mounted: VueWrapper | null = null;

async function openAccount(fetch: FetchLike) {
  const ctx = await buildApi({ mode: 'http', fetch });
  const m = await mountRoot('/account', ctx);
  mounted = m.wrapper;
  await vi.waitFor(() => expect(m.wrapper.find('[data-testid="account"]').exists()).toBe(true));
  return m;
}

const deleteCalls = (server: ReturnType<typeof cloud>) =>
  server.fetch.mock.calls.filter((c) => String(c[0]) === '/api/v1/me' && (c[1] as RequestInit | undefined)?.method === 'DELETE');

/** The delete_shared_project_ids of every DELETE sent. */
const sentIds = (server: ReturnType<typeof cloud>) =>
  deleteCalls(server).map((c) => (JSON.parse(String((c[1] as RequestInit).body)) as { delete_shared_project_ids: string[] }).delete_shared_project_ids);

/* ───────── Wire, mapping and pure rules ───────── */

describe('account deletion wire validators (public/pkg/api JSON tags)', () => {
  it('accept the ADR preview, omitted emails included, and map them to null', () => {
    const body = { ...adrDeletionPreview(), shared_projects: [adrSharedProject()] };
    expect(isWireAccountDeletionPreview(body)).toBe(true);
    expect(mapDeletionPreview(body)).toEqual({
      deleted_projects: [{ id: 'home', name: 'Home' }],
      transferred_projects: [
        { id: 'lab', name: 'Lab', new_owner_email: 'kim@example.com' },
        { id: 'old', name: 'Old Lab', new_owner_email: null },
      ],
      shared_projects: [{ id: 'game', name: 'Game Server', other_members: ['alex@example.com', 'jo@example.com'] }],
      left_memberships: [
        { project_id: 'game', project_name: 'Game Server', role: 'editor', owner_email: 'alex@example.com' },
        { project_id: 'club', project_name: 'Club', role: 'viewer', owner_email: null },
      ],
    });
  });

  it('reject null lists, missing lists and mistyped fields', () => {
    const ok = adrDeletionPreview();
    expect(isWireAccountDeletionPreview({ ...ok, deleted_projects: null })).toBe(false);
    const { left_memberships: _, ...noLeft } = ok;
    expect(isWireAccountDeletionPreview(noLeft)).toBe(false);
    expect(isWireAccountDeletionPreview({ ...ok, transferred_projects: [{ id: 'x', name: 'X', new_owner_email: 3 }] })).toBe(false);
    expect(isWireAccountDeletionPreview({ ...ok, shared_projects: [{ id: 'x', name: 'X', other_members: null }] })).toBe(false);
    expect(isWireAccountDeletionPreview({ ...ok, left_memberships: [{ project_id: 'x', project_name: 'X' }] })).toBe(false);
    expect(isWireAccountDeletionPreview({ ...ok, deleted_projects: [{ id: '', name: 'X' }] })).toBe(false);
  });

  it('accept the 409 DeleteAccountConflict and only that', () => {
    expect(isWireDeleteAccountConflict(adrDeleteConflict())).toBe(true);
    // The confirmed projects are no longer shared: a conflict with none left.
    expect(isWireDeleteAccountConflict(adrDeleteConflict([]))).toBe(true);
    expect(isWireDeleteAccountConflict(adrError('conflict', 'x'))).toBe(false);
    expect(isWireDeleteAccountConflict({ ...adrDeleteConflict(), error: { code: 'rate_limited', message: 'x' } })).toBe(false);
  });
});

describe('account action rules', () => {
  it('matches the confirmation email the way store.NormalizeEmail does', () => {
    expect(confirmEmailMatches('a@example.com', 'a@example.com')).toBe(true);
    expect(confirmEmailMatches('  A@Example.COM\t', 'a@example.com')).toBe(true);
    expect(confirmEmailMatches('a@example.co', 'a@example.com')).toBe(false);
    expect(confirmEmailMatches('a @example.com', 'a@example.com')).toBe(false);
    expect(confirmEmailMatches('', 'a@example.com')).toBe(false);
  });

  it('names the shared projects on the delete button only once the box is ticked', () => {
    const one = [{ id: 'g', name: 'Game Server', other_members: ['x@e.com'] }];
    const two = [...one, { id: 'c', name: 'Club', other_members: ['x@e.com', 'y@e.com'] }];
    expect(deleteButtonLabel([], false)).toBe('Delete account');
    expect(deleteButtonLabel(one, false)).toBe('Delete account');
    expect(deleteButtonLabel(one, true)).toBe('Delete account and Game Server');
    expect(deleteButtonLabel(two, true)).toBe('Delete account and 2 shared projects');
    expect(sharedMemberCount(two)).toBe(3);
  });

  it('reads the export filename from Content-Disposition, refusing unsafe names', () => {
    expect(dispositionFilename(`attachment; filename="${EXPORT_NAME}"`)).toBe(EXPORT_NAME);
    expect(dispositionFilename('attachment; filename=plain.json')).toBe('plain.json');
    expect(dispositionFilename('attachment; filename="../etc/passwd"')).toBeNull();
    expect(dispositionFilename('attachment')).toBeNull();
    expect(dispositionFilename(null)).toBeNull();
    expect(exportFallbackName(NOW)).toBe(EXPORT_NAME);
  });

  it('maps export and delete failures', () => {
    expect(describeExportError(new ApiError(429, 'p', 'x', 'rate_limited', undefined, 120), NOW)).toEqual({
      kind: 'rate_limited', message: expect.any(String), retryAt: NOW + 120_000,
    });
    expect(describeExportError(new ApiError(503, 'p', 'x', 'unavailable', undefined, 10), NOW)).toEqual({
      kind: 'failed', message: 'The export failed (503). Try again in a moment.', retryAt: null,
    });
    expect(describeDeleteError(new ApiError(400, 'p', 'x', 'invalid_request', 'confirm_email'), NOW)).toMatchObject({ kind: 'field', field: 'confirm_email' });
    const conflict = new AccountDeletionConflict(new ApiError(409, 'p', 'x', 'conflict'), [adrSharedProject()]);
    expect(describeDeleteError(conflict, NOW)).toEqual({ kind: 'conflict', shared: [adrSharedProject()] });
  });

  it('DELETE /api/v1/me sends exactly the request body with a JSON Content-Type', async () => {
    const fetch = vi.fn<FetchLike>(async () => noContent());
    await createAuthClient({ fetch }).deleteAccount({ currentPassword: 'pw', confirmEmail: ' A@example.com', confirmedSharedIds: ['game', 'club'] });
    const [url, init] = fetch.mock.calls[0]!;
    expect(url).toBe('/api/v1/me');
    expect(init?.method).toBe('DELETE');
    expect(init?.credentials).toBe('same-origin');
    expect(new Headers(init?.headers).get('Content-Type')).toBe('application/json');
    expect(JSON.parse(String(init?.body))).toEqual({ current_password: 'pw', confirm_email: ' A@example.com', delete_shared_project_ids: ['game', 'club'] });
  });
});

/* ───────── Account page: Download my data ───────── */

describe('Account page: Download my data', () => {
  let clicks: string[];
  const created = vi.fn((_: Blob) => 'blob:zeroaggro/1');
  const revoked = vi.fn();

  beforeEach(() => {
    resetSingletons();
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    vi.setSystemTime(NOW);
    clicks = [];
    created.mockClear();
    revoked.mockClear();
    Object.assign(URL, { createObjectURL: created, revokeObjectURL: revoked });
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      clicks.push(`${this.download}|${this.href}`);
    });
  });
  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    vi.restoreAllMocks();
    vi.useRealTimers();
    document.body.innerHTML = '';
  });

  it('200: shows progress, then downloads the file under the server’s filename', async () => {
    let release!: () => void;
    const server = cloud({ exportRoute: () => new Promise<Response>((r) => (release = () => r(exportOk('attachment; filename="zeroaggro-export-2026-12-11.json"')))) });
    const { wrapper } = await openAccount(server.fetch);

    await wrapper.find('[data-testid="export"]').trigger('click');
    await settle();
    expect(wrapper.find('[data-testid="export-busy"]').text()).toBe('Preparing your export…');
    expect(wrapper.find('[data-testid="export"]').attributes('disabled')).toBeDefined();

    // From here on setTimeout is fake too, to see when the object URL is revoked.
    vi.useRealTimers();
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'] });
    vi.setSystemTime(NOW);
    release();
    // Not vi.waitFor: with fake timers it advances them on every check.
    for (let i = 0; i < 5 && !wrapper.find('[data-testid="export-done"]').exists(); i++) await settle();
    expect(wrapper.find('[data-testid="export-done"]').text()).toBe('Downloaded zeroaggro-export-2026-12-11.json');
    expect(clicks).toEqual(['zeroaggro-export-2026-12-11.json|blob:zeroaggro/1']);
    expect(created).toHaveBeenCalledTimes(1);
    expect(created.mock.calls[0]![0]).toBeInstanceOf(Blob);
    // Not right after click(): Safari and some Firefox versions read the blob later.
    expect(revoked).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(REVOKE_DELAY_MS - 1);
    expect(revoked).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(revoked).toHaveBeenCalledWith('blob:zeroaggro/1');
    expect(wrapper.find('[data-testid="export"]').attributes('disabled')).toBeUndefined();

    const call = server.fetch.mock.calls.find((c) => String(c[0]) === '/api/v1/me/export')!;
    expect((call[1] as RequestInit).credentials).toBe('same-origin');
    expect((call[1] as RequestInit).method).toBe('GET');
  });

  it('the export gets the long timeout; other calls keep the default', async () => {
    const timeout = vi.spyOn(AbortSignal, 'timeout');
    const server = cloud();
    const { wrapper } = await openAccount(server.fetch);
    const before = timeout.mock.calls.length;
    expect(timeout.mock.calls.every((c) => c[0] === REQUEST_TIMEOUT_MS)).toBe(true);
    await wrapper.find('[data-testid="export"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="export-done"]').exists()).toBe(true));
    expect(timeout.mock.calls.slice(before).map((c) => c[0])).toEqual([EXPORT_TIMEOUT_MS]);
    expect(EXPORT_TIMEOUT_MS).toBe(6 * 60_000);
    expect(REQUEST_TIMEOUT_MS).toBe(15_000);
  });

  it('leaving the page aborts a running export, and no download starts', async () => {
    let release!: () => void;
    const server = cloud({ exportRoute: () => new Promise<Response>((r) => (release = () => r(exportOk()))) });
    const { wrapper } = await openAccount(server.fetch);
    await wrapper.find('[data-testid="export"]').trigger('click');
    await settle();
    const init = server.fetch.mock.calls.find((c) => String(c[0]) === '/api/v1/me/export')![1] as RequestInit;
    expect(init.signal?.aborted).toBe(false);
    wrapper.unmount();
    mounted = null;
    expect(init.signal?.aborted).toBe(true);
    release();
    await settle();
    expect(clicks).toEqual([]);
    expect(created).not.toHaveBeenCalled();
  });

  it('200 without a filename falls back to zeroaggro-export-<UTC date>.json', async () => {
    const server = cloud({ exportRoute: () => exportOk(null) });
    const { wrapper } = await openAccount(server.fetch);
    await wrapper.find('[data-testid="export"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="export-done"]').exists()).toBe(true));
    expect(clicks).toEqual([`${EXPORT_NAME}|blob:zeroaggro/1`]);
  });

  it('429: counts down from Retry-After with the button disabled, then re-enables it', async () => {
    const server = cloud({ exportRoute: () => errorJson(429, 'rate_limited', 'too many exports, retry later', undefined, '180') });
    const { wrapper } = await openAccount(server.fetch);
    await wrapper.find('[data-testid="export"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="export-rate"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="export-rate"]').text()).toBe('You can download your data again in 3 min.');
    expect(wrapper.find('[data-testid="export"]').attributes('disabled')).toBeDefined();
    expect(clicks).toEqual([]);

    await vi.advanceTimersByTimeAsync(180_000 - 60_000);
    expect(wrapper.find('[data-testid="export-rate"]').text()).toBe('You can download your data again in 60 s.');
    await vi.advanceTimersByTimeAsync(60_000);
    expect(wrapper.find('[data-testid="export-rate"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="export"]').attributes('disabled')).toBeUndefined();
  });

  it('503: shows the export failure and keeps the button usable', async () => {
    const server = cloud({ exportRoute: () => errorJson(503, 'unavailable', 'too many exports running, retry later', undefined, '10') });
    const { wrapper } = await openAccount(server.fetch);
    await wrapper.find('[data-testid="export"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="export-error"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="export-error"]').text()).toBe('The export failed (503). Try again in a moment.');
    expect(wrapper.find('[data-testid="export"]').attributes('disabled')).toBeUndefined();
  });

  it('network error: a neutral retry line', async () => {
    const server = cloud({ exportRoute: () => Promise.reject(new TypeError('Failed to fetch')) });
    const { wrapper } = await openAccount(server.fetch);
    await wrapper.find('[data-testid="export"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="export-error"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="export-error"]').text()).toBe('Couldn’t reach the server. Check the connection and try again.');
  });

  it('401: drops to sign-in', async () => {
    const server = cloud({ exportRoute: () => errorJson(401, 'unauthorized', 'unauthorized') });
    const { wrapper } = await openAccount(server.fetch);
    await wrapper.find('[data-testid="export"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="login"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="login-notice"]').text()).toBe('Your session ended. Sign in again.');
  });
});

/* ───────── Account page: Delete account dialog ───────── */

describe('Account page: Delete account dialog', () => {
  beforeEach(() => {
    resetSingletons();
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
    vi.setSystemTime(NOW);
  });
  afterEach(() => {
    mounted?.unmount();
    mounted = null;
    vi.useRealTimers();
    document.body.innerHTML = '';
  });

  async function openDialog(server: ReturnType<typeof cloud>) {
    const m = await openAccount(server.fetch);
    await m.wrapper.find('[data-testid="delete"]').trigger('click');
    await settle();
    expect(m.wrapper.find('[data-testid="delete-dialog"]').exists()).toBe(true);
    return m;
  }
  async function ready(w: VueWrapper) {
    await vi.waitFor(() => expect(w.find('[data-testid="del-list"]').exists()).toBe(true));
  }
  async function fill(w: VueWrapper, email = 'a@example.com', password = 'correct horse') {
    await w.find('[data-testid="del-email"]').setValue(email);
    await w.find('[data-testid="del-password"]').setValue(password);
  }
  const submitBtn = (w: VueWrapper) => w.find('[data-testid="del-submit"]');
  const submit = async (w: VueWrapper) => {
    await w.find('.del-form').trigger('submit');
    await settle();
  };

  it('loads the preview fresh on open and lists every category', async () => {
    let release!: () => void;
    const server = cloud({ deletion: () => new Promise<Response>((r) => (release = () => r(json(adrDeletionPreview())))) });
    const { wrapper } = await openDialog(server);
    expect(wrapper.find('[data-testid="del-loading"]').exists()).toBe(true);
    release();
    await ready(wrapper);

    expect(wrapper.find('[data-testid="del-deleted"]').text()).toContain('Home');
    expect(wrapper.find('[data-testid="del-deleted"] .r').text()).toBe('deleted');
    const transferred = wrapper.findAll('[data-testid="del-transferred"] .r').map((n) => n.text());
    expect(transferred).toEqual(['stays · kim@example.com becomes owner', 'stays · another owner becomes owner']);
    const left = wrapper.findAll('[data-testid="del-left"]');
    expect(left[0]!.text()).toContain('Game Server');
    expect(left[0]!.text()).toContain('alex@example.com becomes owner again');
    expect(left[0]!.find('.r').text()).toBe('you leave · project stays');
    expect(left[1]!.text()).not.toContain('becomes owner');
    expect(wrapper.find('[data-testid="del-sessions"]').text()).toBe('All your sessions and remembered devicesended');
    expect(wrapper.find('[data-testid="del-list"] li:last-child').attributes('data-testid')).toBe('del-sessions');
    expect(wrapper.find('[data-testid="del-conflict"]').exists()).toBe(false);

    // Opening again reads the preview again (not cached).
    await wrapper.find('[data-testid="del-cancel"]').trigger('click');
    await settle();
    await wrapper.find('[data-testid="delete"]').trigger('click');
    await settle();
    expect(server.urls().filter((u) => u === '/api/v1/me/deletion')).toHaveLength(2);
  });

  it('keeps the button disabled until the email matches (as the server compares it) and a password is given', async () => {
    const server = cloud();
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    expect(submitBtn(wrapper).attributes('disabled')).toBeDefined();
    // A text input with an email keyboard: type=email may rewrite an IDN domain to punycode.
    expect(wrapper.find('[data-testid="del-email"]').attributes()).toMatchObject({
      type: 'text', inputmode: 'email', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false',
    });

    await wrapper.find('[data-testid="del-email"]').setValue('a@example.co');
    await wrapper.find('[data-testid="del-password"]').setValue('pw');
    expect(submitBtn(wrapper).attributes('disabled')).toBeDefined();
    await wrapper.find('[data-testid="del-email"]').setValue('  A@Example.com ');
    expect(submitBtn(wrapper).attributes('disabled')).toBeUndefined();
    await wrapper.find('[data-testid="del-password"]').setValue('');
    expect(submitBtn(wrapper).attributes('disabled')).toBeDefined();
    await submit(wrapper);
    expect(deleteCalls(server)).toHaveLength(0);
  });

  it('sends exactly the request body with a JSON Content-Type, then lands on sign-in with the deleted notice', async () => {
    const server = cloud();
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper, ' A@Example.com', 'correct horse');
    expect(submitBtn(wrapper).text()).toBe('Delete account');
    await submit(wrapper);

    await vi.waitFor(() => expect(wrapper.find('[data-testid="login"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="login-notice"]').text()).toBe('Your account was deleted. You are signed out.');
    const calls = deleteCalls(server);
    expect(calls).toHaveLength(1);
    const init = calls[0]![1] as RequestInit;
    expect(new Headers(init.headers).get('Content-Type')).toBe('application/json');
    expect(init.credentials).toBe('same-origin');
    // Sent as typed: the server trims and ignores case itself.
    expect(JSON.parse(String(init.body))).toEqual({ current_password: 'correct horse', confirm_email: ' A@Example.com', delete_shared_project_ids: [] });
  });

  it('shared projects: the box gates the button, names the project and sends its ID', async () => {
    const server = cloud({ deletion: { ...adrDeletionPreview(), shared_projects: [adrSharedProject()] } });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    const conflict = wrapper.find('[data-testid="del-conflict"]');
    expect(conflict.text()).toContain('Game Server · alex@example.com, jo@example.com');
    expect(conflict.text()).toContain('Also delete Game Server and everything in it, for all 3 members');
    expect(wrapper.find('[data-testid="del-team-link"]').attributes('href')).toBe('/game/team');
    expect(wrapper.find('[data-testid="del-shared"] .r').text()).toBe('needs a decision');

    await fill(wrapper);
    expect(submitBtn(wrapper).attributes('disabled')).toBeDefined();
    await wrapper.find('[data-testid="del-also-shared"]').setValue(true);
    expect(submitBtn(wrapper).attributes('disabled')).toBeUndefined();
    expect(submitBtn(wrapper).text()).toBe('Delete account and Game Server');
    expect(wrapper.find('[data-testid="del-shared"] .r').text()).toBe('deleted for all');
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="login"]').exists()).toBe(true));
    expect(JSON.parse(String((deleteCalls(server)[0]![1] as RequestInit).body)).delete_shared_project_ids).toEqual(['game']);
  });

  it('several shared projects: the button counts them', async () => {
    const shared = [adrSharedProject(), adrSharedProject('club', 'Club', ['kim@example.com'])];
    const server = cloud({ deletion: { ...adrDeletionPreview(), shared_projects: shared } });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await wrapper.find('[data-testid="del-also-shared"]').setValue(true);
    expect(submitBtn(wrapper).text()).toBe('Delete account and 2 shared projects');
    expect(wrapper.find('[data-testid="del-conflict"]').text()).toContain('Also delete Game Server and Club and everything in them, for all 4 members');
    await submit(wrapper);
    await vi.waitFor(() => expect(deleteCalls(server)).toHaveLength(1));
    expect(sentIds(server)).toEqual([['game', 'club']]);
  });

  it('409: reloads the whole preview, unticks the box and shows the conflict block with an alert', async () => {
    // The preview has no shared project until the DELETE is refused (someone joined meanwhile).
    let reads = 0;
    const later = { ...adrDeletionPreview(), deleted_projects: [], shared_projects: [adrSharedProject('home', 'Home', ['sam@example.com'])] };
    const server = cloud({
      deletion: () => json(reads++ < 2 ? adrDeletionPreview() : later),
      del: () => json(adrDeleteConflict([adrSharedProject('home', 'Home', ['sam@example.com'])]), 409),
    });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-conflict"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="del-notice"]').attributes('role')).toBe('alert');
    expect(wrapper.find('[data-testid="del-conflict"]').text()).toContain('Home · sam@example.com');
    // Every list comes from the reload: Home is no longer in “deleted”.
    expect(wrapper.find('[data-testid="del-deleted"]').exists()).toBe(false);
    expect((wrapper.find('[data-testid="del-also-shared"]').element as HTMLInputElement).checked).toBe(false);
    expect(document.activeElement).toBe(wrapper.find('[data-testid="del-also-shared"]').element);
    expect(submitBtn(wrapper).attributes('disabled')).toBeDefined();
    expect(server.urls().filter((u) => u === '/api/v1/me/deletion')).toHaveLength(3);
    // The form stays filled.
    expect((wrapper.find('[data-testid="del-password"]').element as HTMLInputElement).value).toBe('correct horse');
  });

  it('409: a project that became shared after the last check is sent only once it was confirmed too', async () => {
    let joined = false;
    const game = adrSharedProject();
    const club = adrSharedProject('club', 'Club', ['kim@example.com']);
    const server = cloud({
      deletion: () => json({ ...adrDeletionPreview(), shared_projects: joined ? [game, club] : [game] }),
      del: () => {
        if (joined) return noContent();
        joined = true;
        return json(adrDeleteConflict([game, club]), 409);
      },
    });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await wrapper.find('[data-testid="del-also-shared"]').setValue(true);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.findAll('[data-testid="del-conflict-project"]')).toHaveLength(2));
    expect(wrapper.find('[data-testid="del-notice"]').text()).toBe(
      'Your shared projects changed while this was open. Nothing was deleted. Check the list and confirm again.',
    );
    // Nothing more goes out until the new list is confirmed.
    await submit(wrapper);
    expect(sentIds(server)).toEqual([['game']]);

    await wrapper.find('[data-testid="del-also-shared"]').setValue(true);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="login"]').exists()).toBe(true));
    expect(sentIds(server)).toEqual([['game'], ['game', 'club']]);
  });

  it('409 with none left: the project is no longer shared, so the conflict block goes and the list is new', async () => {
    let left = false;
    const server = cloud({
      deletion: () =>
        json(
          left
            ? { ...adrDeletionPreview(), deleted_projects: [{ id: 'home', name: 'Home' }, { id: 'game', name: 'Game Server' }] }
            : { ...adrDeletionPreview(), shared_projects: [adrSharedProject()] },
        ),
      del: () => {
        left = true;
        return json(adrDeleteConflict([]), 409);
      },
    });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await wrapper.find('[data-testid="del-also-shared"]').setValue(true);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-notice"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="del-notice"]').text()).toBe(
      'Your projects changed while this was open. Nothing was deleted. Check the list again.',
    );
    expect(wrapper.find('[data-testid="del-conflict"]').exists()).toBe(false);
    expect(wrapper.findAll('[data-testid="del-deleted"]')).toHaveLength(2);
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(false);
  });

  it('409 with a failed reload falls back to the server’s shared list', async () => {
    let reads = 0;
    const server = cloud({
      deletion: () => (reads++ < 2 ? json(adrDeletionPreview()) : errorJson(503, 'unavailable', 'x')),
      del: () => json(adrDeleteConflict([adrSharedProject('home', 'Home', ['sam@example.com'])]), 409),
    });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-conflict"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="del-conflict"]').text()).toContain('Home · sam@example.com');
    // Not listed twice: Home was in “deleted” before it became shared.
    expect(wrapper.find('[data-testid="del-deleted"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="del-notice"]').exists()).toBe(true);
  });

  it('re-reads the preview right before deleting: unchanged sends exactly one DELETE', async () => {
    const preview = { ...adrDeletionPreview(), shared_projects: [adrSharedProject()] };
    const server = cloud({ deletion: preview });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await wrapper.find('[data-testid="del-also-shared"]').setValue(true);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="login"]').exists()).toBe(true));
    expect(server.urls().filter((u) => u === '/api/v1/me/deletion')).toHaveLength(2);
    expect(deleteCalls(server)).toHaveLength(1);
  });

  it('re-reads the preview right before deleting: changed shared projects send nothing', async () => {
    let reads = 0;
    const first = { ...adrDeletionPreview(), shared_projects: [adrSharedProject()] };
    const changed = { ...adrDeletionPreview(), shared_projects: [adrSharedProject(), adrSharedProject('club', 'Club', ['kim@example.com'])] };
    const server = cloud({ deletion: () => json(reads++ === 0 ? first : changed) });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await wrapper.find('[data-testid="del-also-shared"]').setValue(true);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-notice"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="del-notice"]').text()).toBe('The projects changed while this was open. Check the list again.');
    expect(wrapper.find('[data-testid="del-notice"]').attributes('role')).toBe('alert');
    expect(wrapper.findAll('[data-testid="del-conflict-project"]')).toHaveLength(2);
    expect((wrapper.find('[data-testid="del-also-shared"]').element as HTMLInputElement).checked).toBe(false);
    expect(deleteCalls(server)).toHaveLength(0);
  });

  it('re-reads the preview right before deleting: a newly deleted project also sends nothing', async () => {
    let reads = 0;
    const changed = { ...adrDeletionPreview(), deleted_projects: [{ id: 'home', name: 'Home' }, { id: 'new', name: 'New' }] };
    const server = cloud({ deletion: () => json(reads++ === 0 ? adrDeletionPreview() : changed) });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-notice"]').exists()).toBe(true));
    expect(wrapper.findAll('[data-testid="del-deleted"]')).toHaveLength(2);
    expect(deleteCalls(server)).toHaveLength(0);
  });

  it('a double submit sends exactly one DELETE', async () => {
    let release!: () => void;
    const server = cloud({ del: () => new Promise<Response>((r) => (release = () => r(noContent()))) });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    const form = wrapper.find('.del-form').element as HTMLFormElement;
    form.requestSubmit();
    form.requestSubmit();
    await settle();
    (submitBtn(wrapper).element as HTMLButtonElement).click();
    await settle();
    release();
    await vi.waitFor(() => expect(wrapper.find('[data-testid="login"]').exists()).toBe(true));
    expect(deleteCalls(server)).toHaveLength(1);
  });

  it('shared projects with the box unticked: a submit sends no DELETE', async () => {
    const server = cloud({ deletion: { ...adrDeletionPreview(), shared_projects: [adrSharedProject()] } });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    (wrapper.find('.del-form').element as HTMLFormElement).requestSubmit();
    await settle();
    await submit(wrapper);
    expect(deleteCalls(server)).toHaveLength(0);
    expect(server.urls().filter((u) => u === '/api/v1/me/deletion')).toHaveLength(1);
  });

  it('leaving the page while the pre-delete check runs sends no DELETE', async () => {
    let reads = 0;
    let release!: () => void;
    const server = cloud({
      deletion: () =>
        reads++ === 0 ? json(adrDeletionPreview()) : new Promise<Response>((r) => (release = () => r(json(adrDeletionPreview())))),
    });
    const { wrapper, router } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await submit(wrapper);
    expect(wrapper.find('[data-testid="del-team-link"]').exists()).toBe(false);
    await router.push('/home/dashboard');
    await settle();
    expect(wrapper.find('[data-testid="delete-dialog"]').exists()).toBe(false);
    release();
    await settle();
    expect(deleteCalls(server)).toHaveLength(0);
  });

  it('the Team & Settings link is inert while a delete runs', async () => {
    let release!: () => void;
    const server = cloud({
      deletion: { ...adrDeletionPreview(), shared_projects: [adrSharedProject()] },
      del: () => new Promise<Response>((r) => (release = () => r(errorJson(503, 'unavailable', 'x')))),
    });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    expect(wrapper.find('a[data-testid="del-team-link"]').exists()).toBe(true);
    await fill(wrapper);
    await wrapper.find('[data-testid="del-also-shared"]').setValue(true);
    await submit(wrapper);
    expect(wrapper.find('a[data-testid="del-team-link"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="del-team-link"]').attributes('aria-disabled')).toBe('true');
    release();
    await settle();
    expect(wrapper.find('a[data-testid="del-team-link"]').exists()).toBe(true);
  });

  it('403 email_unverified on submit: says to confirm the email first, nothing deleted', async () => {
    const server = cloud({ del: () => errorJson(403, 'email_unverified', 'email address not verified') });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.text()).toContain('Confirm your email address first.'));
    expect(wrapper.find('[data-testid="login"]').exists()).toBe(false);
  });

  it('disables every input, the password included, while deleting', async () => {
    let release!: () => void;
    const server = cloud({ del: () => new Promise<Response>((r) => (release = () => r(errorJson(503, 'unavailable', 'x')))) });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await submit(wrapper);
    // A disabled fieldset disables every control inside it (jsdom does not reflect that in :disabled).
    const fieldset = () => wrapper.find('fieldset.del-inputs').element as HTMLFieldSetElement;
    const inside = (testid: string) => fieldset().contains(wrapper.find(`[data-testid="${testid}"]`).element);
    expect(fieldset().disabled).toBe(true);
    expect(inside('del-password')).toBe(true);
    expect(inside('del-password-toggle')).toBe(true);
    expect(inside('del-email')).toBe(true);
    release();
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-error"]').exists()).toBe(true));
    expect(fieldset().disabled).toBe(false);
  });

  it('wrong password: “Password not accepted.”, the password is cleared and the email kept', async () => {
    const server = cloud({ del: () => errorJson(400, 'invalid_request', 'current password is wrong', 'current_password') });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-password-error"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="del-password-error"]').text()).toBe('Password not accepted.');
    expect((wrapper.find('[data-testid="del-password"]').element as HTMLInputElement).value).toBe('');
    expect((wrapper.find('[data-testid="del-email"]').element as HTMLInputElement).value).toBe('a@example.com');
  });

  it('400 confirm_email: an error on the email field', async () => {
    const server = cloud({ del: () => errorJson(400, 'invalid_request', "confirm_email is not this account's email address", 'confirm_email') });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-email-error"]').exists()).toBe(true));
    expect((wrapper.find('[data-testid="del-password"]').element as HTMLInputElement).value).toBe('correct horse');
  });

  it('429: the countdown keeps the button disabled until Retry-After has passed', async () => {
    const server = cloud({ del: () => errorJson(429, 'rate_limited', 'too many attempts', undefined, '42') });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-error"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="del-error"]').text()).toBe('Too many attempts.');
    expect(wrapper.find('[data-testid="del-error-wait"]').text()).toBe('Try again in 42 s.');
    expect(submitBtn(wrapper).attributes('disabled')).toBeDefined();
    await vi.advanceTimersByTimeAsync(42_000);
    expect(submitBtn(wrapper).attributes('disabled')).toBeUndefined();
  });

  it('503: nothing was deleted, try again; the form stays filled', async () => {
    const server = cloud({ del: () => errorJson(503, 'unavailable', 'database unavailable', undefined, '5') });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    await submit(wrapper);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-error"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="del-error"]').text()).toBe('The server couldn’t delete the account right now (503). Nothing was deleted; try again.');
    expect((wrapper.find('[data-testid="del-password"]').element as HTMLInputElement).value).toBe('correct horse');
    expect(wrapper.find('[data-testid="delete-dialog"]').exists()).toBe(true);
  });

  /** A key press where the browser sends it: to the focused element (the body if none). */
  const press = (key: string, shiftKey = false) =>
    (document.activeElement ?? document.body).dispatchEvent(new KeyboardEvent('keydown', { key, shiftKey, bubbles: true, cancelable: true }));

  it('through real focus: after a 503, Esc still closes, Tab stays inside, and focus returns to the trigger', async () => {
    let release!: () => void;
    const server = cloud({ del: () => new Promise<Response>((r) => (release = () => r(errorJson(503, 'unavailable', 'x')))) });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    const dialog = wrapper.find('[data-testid="delete-dialog"]').element as HTMLElement;
    const submitEl = submitBtn(wrapper).element as HTMLButtonElement;
    submitEl.focus();
    submitEl.click();
    await settle();
    // Busy: the focused button is disabled, focus stays in the dialog, Esc is ignored.
    expect(dialog.contains(document.activeElement)).toBe(true);
    press('Escape');
    await settle();
    expect(wrapper.find('[data-testid="delete-dialog"]').exists()).toBe(true);

    release();
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-error"]').exists()).toBe(true));
    await settle();
    expect(dialog.contains(document.activeElement)).toBe(true);
    press('Tab');
    expect(dialog.contains(document.activeElement)).toBe(true);
    expect(document.activeElement).not.toBe(dialog);
    press('Tab', true);
    expect(dialog.contains(document.activeElement)).toBe(true);

    // Focus moved to the page behind (a click there) is pulled back.
    (wrapper.find('[data-testid="sign-out"]').element as HTMLElement).focus();
    expect(dialog.contains(document.activeElement)).toBe(true);

    press('Escape');
    await settle();
    expect(wrapper.find('[data-testid="delete-dialog"]').exists()).toBe(false);
    expect(document.activeElement).toBe(wrapper.find('[data-testid="delete"]').element);
  });

  it('a wrong password moves focus to the cleared password field', async () => {
    const server = cloud({ del: () => errorJson(400, 'invalid_request', 'wrong', 'current_password') });
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    (submitBtn(wrapper).element as HTMLButtonElement).click();
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-password-error"]').exists()).toBe(true));
    await settle();
    expect(document.activeElement).toBe(wrapper.find('[data-testid="del-password"]').element);
  });

  it('traps Tab at both ends', async () => {
    const server = cloud();
    const { wrapper } = await openDialog(server);
    await ready(wrapper);
    await fill(wrapper);
    const submitEl = submitBtn(wrapper).element as HTMLElement;
    submitEl.focus();
    press('Tab');
    expect(document.activeElement).toBe(wrapper.find('[data-testid="del-email"]').element);
    press('Tab', true);
    expect(document.activeElement).toBe(submitEl);
  });

  it('the view shortcuts do not navigate away under the open dialog', async () => {
    const server = cloud();
    const { wrapper, router } = await openDialog(server);
    await ready(wrapper);
    (wrapper.find('[data-testid="delete-dialog"]').element as HTMLElement).focus();
    press('1');
    await settle();
    expect(router.currentRoute.value.fullPath).toBe('/account');
  });

  it('an unverified account gets the explanation instead of the form', async () => {
    const server = cloud({ deletion: () => errorJson(403, 'email_unverified', 'email address not verified') });
    const { wrapper } = await openDialog(server);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-unverified"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="del-unverified"]').text()).toContain('Confirm your email address first');
    expect(wrapper.find('[data-testid="del-email"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="del-submit"]').exists()).toBe(false);
  });

  it('a failed preview shows an error with retry', async () => {
    let calls = 0;
    const server = cloud({ deletion: () => (calls++ === 0 ? errorJson(500, 'internal_error', 'boom') : json(adrDeletionPreview())) });
    const { wrapper } = await openDialog(server);
    await vi.waitFor(() => expect(wrapper.find('[data-testid="del-load-error"]').exists()).toBe(true));
    await wrapper.find('[data-testid="del-retry"]').trigger('click');
    await ready(wrapper);
  });

  it('a 401 on the preview drops to sign-in', async () => {
    const server = cloud({ deletion: () => errorJson(401, 'unauthorized', 'unauthorized') });
    const { wrapper } = await openAccount(server.fetch);
    await wrapper.find('[data-testid="delete"]').trigger('click');
    await vi.waitFor(() => expect(wrapper.find('[data-testid="login"]').exists()).toBe(true));
    expect(wrapper.find('[data-testid="delete-dialog"]').exists()).toBe(false);
  });
});
