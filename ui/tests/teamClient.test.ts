import { describe, expect, it, vi } from 'vitest';
import { ApiError } from '../src/api/errors';
import { createTeamClient } from '../src/api/team';
import { adrError, json } from './adrFixtures';

const member = (over: Record<string, unknown> = {}) => ({
  user_id: 'u1', email: 'mara@example.com', role: 'owner', created_at: '2026-03-03T10:00:00Z', ...over,
});
const invitation = (over: Record<string, unknown> = {}) => ({
  id: 'inv1', email: 'kim@example.org', role: 'viewer', invited_by: 'u1',
  created_at: '2026-12-10T09:00:00Z', expires_at: '2026-12-17T09:00:00Z', ...over,
});
const received = (over: Record<string, unknown> = {}) => ({
  id: 'inv9', project: { id: 'game', name: 'Game Server' }, role: 'editor', invited_by_email: 'alex@example.com',
  expires_at: '2026-12-17T09:00:00Z', ...over,
});

type Call = { url: string; method: string; body: unknown; contentType: string | null };

/** A fetch that answers `answer(url, method)` and records every call. */
function fake(answer: (url: string, method: string) => Response) {
  const calls: Call[] = [];
  const fetch = vi.fn(async (url: string, init?: RequestInit) => {
    const method = init?.method ?? 'GET';
    const headers = (init?.headers ?? {}) as Record<string, string>;
    calls.push({ url, method, body: init?.body ? JSON.parse(String(init.body)) : undefined, contentType: headers['Content-Type'] ?? null });
    return answer(url, method);
  });
  return { fetch, calls };
}

const noContent = () => new Response(null, { status: 204 });

describe('team client (ADR 0005 "Invitations")', () => {
  it('reads members (a bare array), pending and received invitations into view models', async () => {
    const { fetch, calls } = fake((url) =>
      url.endsWith('/members') ? json([member(), member({ user_id: 'u2', email: 'alex@example.com', role: 'janitor' })])
        : url.endsWith('/projects/game/invitations') ? json({ invitations: [invitation({ invited_by: null })] })
        : json({ invitations: [received({ invited_by_email: null })] }));
    const team = createTeamClient({ fetch });

    expect(await team.listMembers('game')).toEqual([
      { user_id: 'u1', email: 'mara@example.com', role: 'owner', joined_at: '2026-03-03T10:00:00Z' },
      // An unknown role falls back to the least-privileged one.
      { user_id: 'u2', email: 'alex@example.com', role: 'viewer', joined_at: '2026-03-03T10:00:00Z' },
    ]);
    expect(await team.listInvitations('game')).toEqual([
      { id: 'inv1', email: 'kim@example.org', role: 'viewer', invited_by: null, created_at: '2026-12-10T09:00:00Z', expires_at: '2026-12-17T09:00:00Z' },
    ]);
    expect(await team.listMyInvitations()).toEqual([
      { id: 'inv9', project: { id: 'game', name: 'Game Server' }, role: 'editor', invited_by_email: null, expires_at: '2026-12-17T09:00:00Z' },
    ]);
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      'GET /api/v1/projects/game/members',
      'GET /api/v1/projects/game/invitations',
      'GET /api/v1/invitations',
    ]);
  });

  it('sends every change as JSON, IDs as one escaped segment (the CSRF rule covers bodiless ones too)', async () => {
    const { fetch, calls } = fake((url, method) =>
      method === 'PATCH' ? json(member({ user_id: 'u/2', role: 'editor' }))
        : method === 'POST' && url.endsWith('/invitations') ? json(invitation(), 202)
        : noContent());
    const team = createTeamClient({ fetch });

    expect((await team.setMemberRole('my proj', 'u/2', 'editor')).role).toBe('editor');
    await team.removeMember('my proj', 'u/2');
    expect((await team.invite('my proj', 'kim@example.org', 'viewer')).id).toBe('inv1');
    await team.revokeInvitation('my proj', 'inv/1');
    await team.acceptInvitation('inv 9');
    await team.declineInvitation('inv 9');

    expect(calls.map((c) => [c.method, c.url, c.body, c.contentType])).toEqual([
      ['PATCH', '/api/v1/projects/my%20proj/members/u%2F2', { role: 'editor' }, 'application/json'],
      ['DELETE', '/api/v1/projects/my%20proj/members/u%2F2', {}, 'application/json'],
      ['POST', '/api/v1/projects/my%20proj/invitations', { email: 'kim@example.org', role: 'viewer' }, 'application/json'],
      ['DELETE', '/api/v1/projects/my%20proj/invitations/inv%2F1', {}, 'application/json'],
      ['POST', '/api/v1/invitations/inv%209/accept', {}, 'application/json'],
      ['POST', '/api/v1/invitations/inv%209/decline', {}, 'application/json'],
    ]);
  });

  it('rejects a malformed body instead of showing part of it', async () => {
    const team = createTeamClient({
      fetch: async (url) => (url.endsWith('/members') ? json([member(), member({ email: 7 })]) : json({ invitations: null })),
    });
    await expect(team.listMembers('game')).rejects.toMatchObject({ message: 'Unexpected response shape' });
    await expect(team.listMyInvitations()).rejects.toMatchObject({ message: 'Unexpected response shape' });
  });

  it('passes the error envelope through: 409 conflict, 429 with Retry-After', async () => {
    const team = createTeamClient({
      fetch: async (url) =>
        url.endsWith('/members/u1')
          ? json(adrError('conflict', 'a project must keep at least one owner'), 409)
          : new Response(JSON.stringify(adrError('rate_limited', 'too many invitations, retry later')), {
              status: 429,
              headers: { 'Content-Type': 'application/json', 'Retry-After': '1020' },
            }),
    });
    await expect(team.setMemberRole('game', 'u1', 'editor')).rejects.toMatchObject({ status: 409, code: 'conflict' });
    const err = await team.invite('game', 'sam@example.com', 'editor').catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 429, code: 'rate_limited', retryAfterSec: 1020 });
  });

  it('a 401 ends the session it started in, like a read', async () => {
    const auth = { generation: vi.fn(() => 7), unauthorized: vi.fn() };
    const team = createTeamClient({ fetch: async () => json(adrError('unauthorized', 'no session'), 401), auth });
    await expect(team.acceptInvitation('inv9')).rejects.toMatchObject({ status: 401 });
    expect(auth.unauthorized).toHaveBeenCalledWith(7);
  });
});
