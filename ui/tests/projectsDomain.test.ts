/** The pure rules of a project's life (#249): names, quotas, what a deletion removes, failures. */
import { describe, expect, it } from 'vitest';
import { ApiError } from '../src/api/errors';
import { ProjectSharedConflict } from '../src/api/projects';
import type { Account, ProjectDeletionPreview } from '../src/api/types';
import { appNameProblem } from '../src/domain/analytics';
import { MAX_NAME, nameFault } from '../src/domain/names';
import {
  analyticsPlanLine,
  confirmNameMatches,
  deletionRows,
  describeProjectError,
  everyMember,
  ownedPhrase,
  ownedQuota,
  planName,
  projectNameProblem,
  projectQuotas,
  quotaLimitNote,
  retentionParts,
  sameMembers,
  seatsFullText,
  seatsLine,
  type ProjectAction,
} from '../src/domain/projects';
import { TRIAL_LIMITS, wirePreview } from './projectHarness';

const NOW = Date.parse('2026-12-23T12:00:00Z');
const RULE = 'Enter a name for the project (1 to 100 characters).';

describe('names (store cleanName)', () => {
  it.each([
    ['', 'empty'],
    [' \t\n ', 'empty'],
    ['a', null],
    ['  padded  ', null],
    ['x'.repeat(MAX_NAME), null],
    [`  ${'x'.repeat(MAX_NAME)}  `, null],
    ['x'.repeat(MAX_NAME + 1), 'too_long'],
    // Characters, not UTF-16 units: 100 emoji fit.
    ['🚀'.repeat(MAX_NAME), null],
    ['🚀'.repeat(MAX_NAME + 1), 'too_long'],
    ['a\u0007b', 'control'],
    ['a\u0085b', 'control'],
  ])('%j → %s', (name, fault) => {
    expect(nameFault(name)).toBe(fault);
  });

  it('words the faults for projects and for apps', () => {
    expect(projectNameProblem(' ')).toBe(RULE);
    expect(projectNameProblem('x'.repeat(101))).toBe(RULE);
    expect(projectNameProblem('a\nb')).toBe('Remove control characters.');
    expect(projectNameProblem('Starfall')).toBeNull();
    expect(appNameProblem(' ')).toBe('Give the app a name.');
    expect(appNameProblem('x'.repeat(101))).toBe('Use at most 100 characters.');
  });

  it('confirms only the exact name, ignoring surrounding space', () => {
    expect(confirmNameMatches(' Game Server ', 'Game Server')).toBe(true);
    expect(confirmNameMatches('game server', 'Game Server')).toBe(false);
    expect(confirmNameMatches('Game  Server', 'Game Server')).toBe(false);
    expect(confirmNameMatches('  ', '')).toBe(false);
  });
});

describe('quotas', () => {
  const account = (over: Partial<Account> = {}): Account => ({
    user: { id: 'u1', email: 'a@example.com', created_at: '', email_verified: true, has_password: true }, memberships: [], passkey_count: 0, ...over,
  });

  it('owned projects: null until known, full at and above the limit', () => {
    expect(ownedQuota(null)).toBeNull();
    expect(ownedQuota(account())).toBeNull();
    expect(ownedQuota(account({ owned_projects: 2 }))).toBeNull();
    expect(ownedQuota(account({ account_tier: 'trial', owned_projects: 2, max_owned_projects: 3 }))).toEqual({ owned: 2, max: 3, plan: 'Trial', full: false });
    expect(ownedQuota(account({ owned_projects: 3, max_owned_projects: 3 }))).toEqual({ owned: 3, max: 3, plan: null, full: true });
    expect(ownedQuota(account({ owned_projects: 0, max_owned_projects: 0 }))!.full).toBe(true);
  });

  it('words the owned projects at one, several and above the limit', () => {
    const q = (owned: number, max: number) => ownedPhrase({ owned, max, plan: null, full: true });
    expect(q(1, 1)).toBe('the 1 project');
    expect(q(3, 3)).toBe('all 3 projects');
    expect(q(4, 3)).toBe('4 of 3 projects');
    expect(q(2, 1)).toBe('2 of 1 project');
  });

  it('names known plans and keeps an unknown tier’s own word', () => {
    expect(planName('pro')).toBe('Pro');
    expect(planName('studio')).toBe('Studio');
  });

  it('meters: unknown usage is neither full nor zero; a zero limit is full', () => {
    const [agents, members, apps] = projectQuotas({ ...TRIAL_LIMITS, max_analytics_apps: 0 }, { agents: null, members: 4, apps: 0 });
    expect(agents).toMatchObject({ used: null, pct: 0, full: false });
    expect(members).toMatchObject({ used: 4, max: 3, pct: 100, full: true });
    expect(apps).toMatchObject({ used: 0, pct: 100, full: true });
  });

  it('lists the full quotas', () => {
    expect(quotaLimitNote(projectQuotas(TRIAL_LIMITS, { agents: 1, members: 1, apps: 1 }), 'trial')).toBeNull();
    expect(quotaLimitNote(projectQuotas(TRIAL_LIMITS, { agents: 10, members: 3, apps: 1 }), 'trial')).toBe('At the Trial limit: Agents and Members.');
  });

  it('seats, retention and the drawer line', () => {
    expect(seatsLine(1, 2)).toBe('1 member and 2 invitations');
    expect(seatsFullText(2, 3, 'trial')).toBeNull();
    expect(seatsFullText(3, 3, 'trial')).toBe('All 3 seats of the Trial plan are taken. Remove a member or revoke an invitation to invite someone else.');
    expect(seatsFullText(1, 1, 'free')).toBe('The Free plan has no seats for other members.');
    expect(retentionParts(TRIAL_LIMITS)).toEqual({ raw: '30 days', rollups: '365 days' });
    expect(analyticsPlanLine(1, TRIAL_LIMITS)).toBe('1 of 3 apps · 100,000 events/day per app · 30d analytics retention');
    expect(analyticsPlanLine(0, { ...TRIAL_LIMITS, max_analytics_apps: 1 })).toMatch(/^0 of 1 app ·/);
  });
});

describe('what a deletion removes', () => {
  const rows = (over: Partial<ProjectDeletionPreview>) =>
    deletionRows({ ...wirePreview(), ...over } as ProjectDeletionPreview).map((r) => [r.id, r.what, r.outcome]);

  it('lists only what exists, with exact counts', () => {
    expect(rows({ agents: 1, sources: 6, sinks: 0, analytics_apps: 2, pending_invitations: 1 })).toEqual([
      ['agents', '1 agent', 'deleted'],
      ['sources', '6 sources', 'deleted'],
      ['apps', '2 analytics apps', 'deleted'],
      ['invitations', '1 pending invitation', 'cancelled'],
    ]);
  });

  it('says so for an empty project, also with an open invitation', () => {
    const none = { agents: 0, sources: 0, sinks: 0, analytics_apps: 0 };
    expect(rows(none)).toEqual([['empty', 'The empty project', 'deleted']]);
    expect(rows({ ...none, pending_invitations: 2 }).map((r) => r[0])).toEqual(['empty', 'invitations']);
  });

  it('counts the user among everyone who loses it, and compares members in any order', () => {
    expect(everyMember(['x'])).toBe('both members');
    expect(everyMember(['x', 'y'])).toBe('all 3 members');
    expect(sameMembers(['a', 'b'], ['b', 'a'])).toBe(true);
    expect(sameMembers(['a', 'b'], ['a', 'c'])).toBe(false);
    expect(sameMembers(['a'], ['a', 'b'])).toBe(false);
  });
});

describe('failed requests', () => {
  const api = (status: number, code?: ApiError['code'], field?: string, retryAfter?: number) => new ApiError(status, '/x', 'server words', code, field, retryAfter);
  const say = (err: unknown, action: ProjectAction) => describeProjectError(err, action, NOW);

  it('429 waits for Retry-After and says nothing happened', () => {
    expect(say(api(429, 'rate_limited', undefined, 180), 'create')).toMatchObject({
      lead: 'Nothing was created.', text: 'Too many new projects in a short time.', retryAt: NOW + 180_000, stale: false,
    });
    expect(say(api(429, 'rate_limited', undefined, 5), 'delete').lead).toBe('Nothing was deleted.');
  });

  it('a lost answer never claims that a change failed, and refetches', () => {
    for (const status of [0, 200, 503]) {
      expect(say(api(status), 'create')).toMatchObject({ lead: 'It’s unclear whether the project was created.', stale: true });
      expect(say(api(status), 'delete')).toMatchObject({ lead: 'It’s unclear whether the project was deleted.', stale: true });
      expect(say(api(status), 'rename')).toMatchObject({ text: 'Couldn’t confirm that the name was saved. Check your connection and try again.', stale: true });
    }
    // Reading changes nothing.
    expect(say(api(0), 'preview')).toMatchObject({ lead: '', stale: false });
    expect(say(api(503), 'preview').text).toBe('Couldn’t load what would be deleted (503). Try again in a moment.');
  });

  it('maps every refusal of the API', () => {
    expect(say(api(403, 'plan_limit_exceeded'), 'create')).toMatchObject({ kind: 'plan_limit', lead: 'Project limit reached.', stale: true });
    expect(say(api(403, 'email_unverified'), 'create')).toMatchObject({ kind: 'unverified' });
    expect(say(api(400, 'invalid_request', 'name'), 'rename')).toMatchObject({ field: 'name', text: RULE });
    expect(say(api(400, 'invalid_request', 'confirm_name'), 'delete')).toMatchObject({ field: 'confirm_name', stale: true });
    expect(say(api(403, 'forbidden'), 'rename')).toMatchObject({ kind: 'forbidden', stale: true });
    expect(say(api(404, 'not_found'), 'delete')).toMatchObject({ kind: 'gone', stale: true });
    expect(say(api(401, 'unauthorized'), 'rename').text).toBe('Your session ended. Sign in again.');
    expect(say(api(400, 'invalid_request'), 'create').text).toBe('Creating the project failed (400).');
    expect(say(new Error('boom'), 'create').text).toBe('Creating the project failed. Try again.');
    expect(say(new ProjectSharedConflict(api(409, 'conflict'), ['x@example.com']), 'delete')).toMatchObject({ kind: 'conflict', otherMembers: ['x@example.com'] });
  });
});
