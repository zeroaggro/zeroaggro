/**
 * Who can use a cloud project (ADR 0005 "Invitations"): its members, the invitations its owners
 * send, and the invitations waiting for the signed-in user. Cloud only (ApiCapabilities.account);
 * the relay has no members. Every request belongs to the signed-in session, so a 401 ends it like
 * a read does. Failures are ApiErrors; what a screen says about them is domain/team.ts.
 */
import { endpoints } from './endpoints';
import { ApiError } from './errors';
import { checkedBody, createSessionCaller, type HttpClientOptions } from './http';
import { mapInvitation, mapMember, mapReceivedInvitation } from './map';
import type { PendingInvitation, ProjectRole, ReceivedInvitation, TeamMember } from './types';
import { isWireInvitation, isWireInvitationsResponse, isWireMember, isWireMembersResponse, isWireReceivedInvitationsResponse } from './wire';

export interface TeamClient {
  /** Any member reads the list, in join order. */
  listMembers(projectId: string): Promise<TeamMember[]>;
  /** Owner only. 409 `conflict` when it would leave the project without an owner. */
  setMemberRole(projectId: string, userId: string, role: ProjectRole): Promise<TeamMember>;
  /**
   * Owner only; also revokes the invitations that member sent for this project. 409 `conflict`
   * for the last owner.
   */
  removeMember(projectId: string, userId: string): Promise<void>;
  /** Owner only: the pending invitations. */
  listInvitations(projectId: string): Promise<PendingInvitation[]>;
  /**
   * Owner only. Mails the same invitation whether or not the address has an account; inviting a
   * pending address again renews it. 409 `conflict` for a member's address or at the 100-pending
   * cap, 429 with Retry-After on the invitation mail limits.
   */
  invite(projectId: string, email: string, role: ProjectRole): Promise<PendingInvitation>;
  /** Owner only. 404 for an invitation that is gone. */
  revokeInvitation(projectId: string, invitationId: string): Promise<void>;
  /** The invitations pending for the signed-in user's own address. */
  listMyInvitations(): Promise<ReceivedInvitation[]>;
  /** Joins the project with the invited role. Every invitation that is not pending is one 404. */
  acceptInvitation(invitationId: string): Promise<void>;
  /** The same 404 as accept for one that is not pending. */
  declineInvitation(invitationId: string): Promise<void>;
}

export function createTeamClient(options: HttpClientOptions = {}): TeamClient {
  const call = createSessionCaller(options);

  return {
    async listMembers(projectId) {
      const path = endpoints.members(projectId);
      return checkedBody(await call(path), path, isWireMembersResponse).map(mapMember);
    },
    async setMemberRole(projectId, userId, role) {
      const path = endpoints.member(projectId, userId);
      return mapMember(checkedBody(await call(path, { method: 'PATCH', json: { role } }), path, isWireMember));
    },
    async removeMember(projectId, userId) {
      await call(endpoints.member(projectId, userId), { method: 'DELETE' });
    },
    async listInvitations(projectId) {
      const path = endpoints.projectInvitations(projectId);
      return checkedBody(await call(path), path, isWireInvitationsResponse).invitations.map(mapInvitation);
    },
    async invite(projectId, email, role) {
      const path = endpoints.projectInvitations(projectId);
      return mapInvitation(checkedBody(await call(path, { method: 'POST', json: { email, role } }), path, isWireInvitation));
    },
    async revokeInvitation(projectId, invitationId) {
      await call(endpoints.projectInvitation(projectId, invitationId), { method: 'DELETE' });
    },
    async listMyInvitations() {
      const path = endpoints.myInvitations();
      return checkedBody(await call(path), path, isWireReceivedInvitationsResponse).invitations.map(mapReceivedInvitation);
    },
    async acceptInvitation(invitationId) {
      await call(endpoints.acceptInvitation(invitationId), { method: 'POST' });
    },
    async declineInvitation(invitationId) {
      await call(endpoints.declineInvitation(invitationId), { method: 'POST' });
    },
  };
}

/** The demo has no accounts (`capabilities.account` is false), so nothing calls this. */
export function createUnsupportedTeamClient(): TeamClient {
  const no = (): Promise<never> => Promise.reject(new ApiError(0, 'fixture:team', 'The demo has no project members', 'not_found'));
  return {
    listMembers: no,
    setMemberRole: no,
    removeMember: no,
    listInvitations: no,
    invite: no,
    revokeInvitation: no,
    listMyInvitations: no,
    acceptInvitation: no,
    declineInvitation: no,
  };
}
