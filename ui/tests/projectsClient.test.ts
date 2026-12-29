/**
 * The project lifecycle client (#249, docs/adr/0003-read-api.md "Project details and lifecycle"):
 * requests, the wire guards and the mapping, against the bodies cloud/internal/api answers.
 */
import { describe, expect, it, vi } from 'vitest';
import { ApiError, changeOutcomeUnknown } from '../src/api/errors';
import { createFixtureApi } from '../src/api/fixture';
import { mapAccount } from '../src/api/map';
import { createProjectsClient, ProjectSharedConflict } from '../src/api/projects';
import { isWireMeResponse, isWireProjectDeletionPreview, isWireProjectDetails, isWireProjectSharedConflict } from '../src/api/wire';
import { adrCloudMe, adrError, json } from './adrFixtures';
import { noContent, rateLimited } from './authHarness';
import { wireDetails, wirePreview } from './projectHarness';

type Call = { url: string; method: string; body: unknown };

function fake(answer: (url: string, method: string) => Response) {
  const calls: Call[] = [];
  const fetch = vi.fn(async (url: string, init?: RequestInit) => {
    const method = init?.method ?? 'GET';
    calls.push({ url, method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    return answer(url, method);
  });
  return { client: createProjectsClient({ fetch }), fetch, calls };
}

const caught = (p: Promise<unknown>) => p.then(() => null, (e: unknown) => e as ApiError);

describe('projects client', () => {
  it('reads the details with the caller’s role, the billing flag and the limits', async () => {
    const { client, calls } = fake(() => json(wireDetails({ role: 'editor', billing_owner: false })));
    expect(await client.get('game')).toEqual({
      project: { id: 'game', name: 'Game Server', plan_tier: 'trial', created_at: '2026-03-03T09:00:00Z' },
      role: 'editor',
      billing_owner: false,
      limits: {
        max_agents: 10,
        max_members: 3,
        max_analytics_apps: 3,
        analytics_daily_events: 100_000,
        analytics_retention_days: 30,
        analytics_rollup_retention_days: 365,
      },
    });
    expect(calls).toEqual([{ url: '/api/v1/projects/game', method: 'GET', body: undefined }]);
  });

  it('creates, renames, previews and deletes with exactly the documented bodies', async () => {
    const { client, calls } = fake((url, method) => {
      if (method === 'POST') return json({ project: wireDetails().project, role: 'owner' }, 201);
      if (method === 'DELETE') return noContent();
      return url.endsWith('/deletion') ? json(wirePreview()) : json(wireDetails());
    });
    expect((await client.create('Starfall')).role).toBe('owner');
    expect((await client.rename('a/b', 'New')).project.name).toBe('Game Server');
    expect(await client.deletionPreview('a/b')).toEqual(wirePreview());
    await expect(client.delete('a/b', 'Game Server', true)).resolves.toBeUndefined();
    // IDs are one escaped path segment.
    expect(calls).toEqual([
      { url: '/api/v1/projects', method: 'POST', body: { name: 'Starfall' } },
      { url: '/api/v1/projects/a%2Fb', method: 'PATCH', body: { name: 'New' } },
      { url: '/api/v1/projects/a%2Fb/deletion', method: 'GET', body: undefined },
      { url: '/api/v1/projects/a%2Fb', method: 'DELETE', body: { confirm_name: 'Game Server', delete_shared: true } },
    ]);
  });

  it('turns the 409 of a shared project into ProjectSharedConflict with the members', async () => {
    const { client } = fake(() => json({ ...adrError('conflict', 'shared'), other_members: ['alex@example.com'] }, 409));
    const err = await caught(client.delete('game', 'Game Server', false));
    expect(err).toBeInstanceOf(ProjectSharedConflict);
    expect((err as ProjectSharedConflict).otherMembers).toEqual(['alex@example.com']);
    expect(err).toMatchObject({ status: 409, code: 'conflict' });
  });

  it('keeps any other failure as it is: a 409 without members, a field, a Retry-After', async () => {
    const plain = await caught(fake(() => json(adrError('conflict', 'busy'), 409)).client.delete('game', 'x', false));
    expect(plain).toBeInstanceOf(ApiError);
    expect(plain).not.toBeInstanceOf(ProjectSharedConflict);
    expect(await caught(fake(() => json(adrError('invalid_request', 'no', 'confirm_name'), 400)).client.delete('game', 'x', false))).toMatchObject({
      status: 400,
      field: 'confirm_name',
    });
    expect(await caught(fake(() => rateLimited(180)).client.create('x'))).toMatchObject({ status: 429, retryAfterSec: 180 });
  });

  it('refuses a 2xx body that is not the documented shape', async () => {
    const broken = wireDetails();
    delete (broken.limits as Partial<typeof broken.limits>).max_agents;
    expect(await caught(fake(() => json(broken)).client.get('game'))).toMatchObject({ status: 200, message: 'Unexpected response shape' });
    expect(await caught(fake(() => json({}, 201)).client.create('x'))).toBeInstanceOf(ApiError);
  });

  it('the demo can’t change projects', async () => {
    const { projects, capabilities } = createFixtureApi();
    expect(capabilities.account).toBe(false);
    for (const p of [projects.get('x'), projects.create('x'), projects.rename('x', 'y'), projects.deletionPreview('x'), projects.delete('x', 'x', false)]) {
      await expect(p).rejects.toBeInstanceOf(ApiError);
    }
  });
});

describe('wire guards', () => {
  it('details: every limit is a count and the flag a boolean', () => {
    expect(isWireProjectDetails(wireDetails())).toBe(true);
    expect(isWireProjectDetails(wireDetails({ billing_owner: 'yes' }))).toBe(false);
    expect(isWireProjectDetails(wireDetails({ limits: { ...wireDetails().limits, max_members: -1 } }))).toBe(false);
    expect(isWireProjectDetails(wireDetails({ limits: null }))).toBe(false);
  });

  it('deletion preview: other_members is a list of strings, the counts are counts', () => {
    expect(isWireProjectDeletionPreview(wirePreview())).toBe(true);
    expect(isWireProjectDeletionPreview(wirePreview({ other_members: null }))).toBe(false);
    expect(isWireProjectDeletionPreview(wirePreview({ sinks: 1.5 }))).toBe(false);
    expect(isWireProjectDeletionPreview(wirePreview({ project: { id: '', name: 'x' } }))).toBe(false);
  });

  it('shared conflict: needs the conflict code and the members', () => {
    expect(isWireProjectSharedConflict({ ...adrError('conflict', 'm'), other_members: [] })).toBe(true);
    expect(isWireProjectSharedConflict({ ...adrError('forbidden', 'm'), other_members: [] })).toBe(false);
    expect(isWireProjectSharedConflict(adrError('conflict', 'm'))).toBe(false);
  });

  it('/me: the quota fields are optional (older server) but checked when present', () => {
    expect(isWireMeResponse(adrCloudMe())).toBe(true);
    const me = { ...adrCloudMe(), account_tier: 'trial', owned_projects: 2, max_owned_projects: 3 };
    expect(isWireMeResponse(me)).toBe(true);
    expect(mapAccount(me)).toMatchObject({ account_tier: 'trial', owned_projects: 2, max_owned_projects: 3 });
    expect(mapAccount(adrCloudMe()).max_owned_projects).toBeUndefined();
    expect(isWireMeResponse({ ...me, owned_projects: '2' })).toBe(false);
    expect(isWireMeResponse({ ...me, max_owned_projects: -1 })).toBe(false);
  });
});

describe('changeOutcomeUnknown', () => {
  it.each([
    [0, true], // no answer
    [200, true], // unreadable 2xx
    [502, true],
    [409, false],
    [429, false],
  ])('status %i → %s', (status, unknown) => {
    expect(changeOutcomeUnknown(new ApiError(status, '/x', 'm'))).toBe(unknown);
  });
  it('is false for anything that is not an API failure', () => {
    expect(changeOutcomeUnknown(new Error('x'))).toBe(false);
  });
});
