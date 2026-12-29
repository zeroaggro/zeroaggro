import { describe, expect, it } from 'vitest';
import { ApiError } from '../src/api/errors';
import type { TeamMember } from '../src/api/types';
import {
  describeTeamError,
  expiryLabel,
  failureText,
  invitedByLabel,
  isMemberAddress,
  NO_LONGER_OWNER,
  PLAN_LIMIT_LEAD,
  PLAN_LIMIT_TEXT,
  pendingInvitationLine,
  pendingInvitationsLabel,
  stripHeading,
} from '../src/domain/team';

const NOW = new Date(2026, 11, 12, 12, 0).getTime();
const err = (status: number, code = 'conflict', retryAfterSec?: number) => new ApiError(status, '/x', 'msg', code as never, undefined, retryAfterSec);
const members: TeamMember[] = [
  { user_id: 'u1', email: 'mara@example.com', role: 'owner', joined_at: '2026-03-03T09:00:00Z' },
  { user_id: 'u2', email: 'Alex@Example.com', role: 'editor', joined_at: '2026-04-09T09:00:00Z' },
];
const text = (...a: Parameters<typeof describeTeamError>) => failureText(describeTeamError(...a));
const GONE = 'This invitation is no longer available. It may have expired, been revoked or already been used. Ask the project’s owner for a new one.';

describe('team failures (mockup B1/B2)', () => {
  it('invite 409: a member’s address (trimmed, any case) vs the 100-pending cap', () => {
    expect(text(err(409), 'invite', NOW, { email: '  alex@example.COM ', members })).toBe('alex@example.COM is already a member of this project.');
    expect(text(err(409), 'invite', NOW, { email: 'sam@example.com', members })).toBe(
      'This project has 100 pending invitations. Revoke some before you invite more.',
    );
  });

  it('invite 429 waits Retry-After; 400 asks for a valid address', () => {
    const f = describeTeamError(err(429, 'rate_limited', 17 * 60), 'invite', NOW);
    expect(f.text).toBe('Too many invitations right now.');
    expect(f.retryAt).toBe(NOW + 17 * 60 * 1000);
    expect(text(err(400, 'invalid_request'), 'invite', NOW)).toBe('Enter a valid email address.');
  });

  it('invite 403 plan_limit_exceeded shows the server’s limit as an upgrade hint', () => {
    const limit = new ApiError(403, '/x', 'the project’s plan allows at most 3 members, pending invitations included', 'plan_limit_exceeded');
    const f = describeTeamError(limit, 'invite', NOW);
    expect(f.lead).toBe(PLAN_LIMIT_LEAD);
    expect(f.text).toBe('the project’s plan allows at most 3 members, pending invitations included');
    expect(describeTeamError(new ApiError(403, '/x', ' ', 'plan_limit_exceeded'), 'invite', NOW).text).toBe(PLAN_LIMIT_TEXT);
    // Other actions keep the generic owner note.
    expect(text(limit, 'role', NOW)).toBe(NO_LONGER_OWNER);
  });

  it('403 on any owner action says the user may no longer be an owner', () => {
    for (const a of ['invite', 'role', 'remove', 'revoke'] as const) expect(text(err(403, 'forbidden'), a, NOW)).toBe(NO_LONGER_OWNER);
    expect(NO_LONGER_OWNER).toBe(
      'You are no longer an owner of this project, or the server couldn’t save the change. Reload to see the current members.',
    );
  });

  it('role / remove 409: the last owner', () => {
    const role = describeTeamError(err(409), 'role', NOW, { projectName: 'Game Server' });
    expect(role.lead).toBe('Game Server needs at least one owner.');
    expect(failureText(role)).toBe('Game Server needs at least one owner. Make another member owner before you change your own role.');
    expect(text(err(409), 'remove', NOW, { projectName: 'Game Server' })).toBe(
      'Game Server needs at least one owner. Make another member owner before you remove this one.',
    );
  });

  it('accept / decline 404 is one neutral note; revoke 404 is gone too', () => {
    for (const a of ['accept', 'decline', 'revoke'] as const) {
      const f = describeTeamError(err(404, 'not_found'), a, NOW);
      expect(f.gone).toBe(true);
      expect(failureText(f)).toBe(GONE);
    }
  });

  it('accept / decline 5xx: nothing changed, try again', () => {
    expect(text(err(503, 'internal_error'), 'accept', NOW)).toBe('Couldn’t accept the invitation (503). Nothing changed; try again.');
    expect(text(err(500, 'internal_error'), 'decline', NOW)).toBe('Couldn’t decline the invitation (500). Nothing changed; try again.');
    expect(describeTeamError(err(503, 'internal_error'), 'accept', NOW).gone).toBe(false);
  });

  it('network and non-ApiError failures', () => {
    expect(text(err(0, 'internal_error'), 'accept', NOW)).toBe('Couldn’t reach the server. Check the connection and try again.');
    expect(text(new Error('boom'), 'invite', NOW)).toBe('Something went wrong. Try again.');
  });
});

describe('invitation labels', () => {
  const at = (d: number, h = 9) => new Date(2026, 11, d, h, 0).toISOString();

  it('expiry: tomorrow and under 48 h is soon; later dates name the day', () => {
    expect(expiryLabel(at(13), NOW)).toEqual({ text: 'expires tomorrow', soon: true });
    expect(expiryLabel(at(12, 18), NOW)).toEqual({ text: 'expires today', soon: true });
    expect(expiryLabel(at(17), NOW)).toEqual({ text: 'expires 17 Dec', soon: false });
    expect(expiryLabel(at(14, 9), NOW)).toEqual({ text: 'expires 14 Dec', soon: true });
    expect(expiryLabel(at(11), NOW)).toEqual({ text: 'expired', soon: true });
  });

  it('invited by: you, a member’s address, else nothing', () => {
    expect(invitedByLabel({ invited_by: 'u1' }, 'u1', members)).toBe('you');
    expect(invitedByLabel({ invited_by: 'u2' }, 'u1', members)).toBe('Alex@Example.com');
    expect(invitedByLabel({ invited_by: 'gone' }, 'u1', members)).toBeNull();
    expect(invitedByLabel({ invited_by: null }, 'u1', members)).toBeNull();
    expect(pendingInvitationLine({ invited_by: 'u1', expires_at: at(13) }, 'u1', members, NOW)).toEqual({ text: 'Invited by you · expires tomorrow', soon: true });
    expect(pendingInvitationLine({ invited_by: null, expires_at: at(19) }, 'u1', members, NOW)).toEqual({ text: 'Expires 19 Dec', soon: false });
  });

  it('strip heading and badge label', () => {
    expect(stripHeading(1, 'sam@example.com')).toBe('One invitation for sam@example.com');
    expect(stripHeading(2, 'sam@example.com')).toBe('Two invitations for sam@example.com');
    expect(stripHeading(5, 'sam@example.com')).toBe('5 invitations for sam@example.com');
    expect(stripHeading(0, 'sam@example.com')).toBe('Invitations');
    expect(stripHeading(1, null)).toBe('One invitation');
    expect(pendingInvitationsLabel(1)).toBe('1 pending invitation');
    expect(pendingInvitationsLabel(3)).toBe('3 pending invitations');
  });

  it('member addresses compare trimmed and lower-cased', () => {
    expect(isMemberAddress(' ALEX@example.com', members)).toBe(true);
    expect(isMemberAddress('kim@example.org', members)).toBe(false);
  });
});
