/**
 * The life of a cloud project (#249): its details and limits, creating, renaming and deleting it.
 * Cloud only (ApiCapabilities.account); the relay's project comes from its config file. Every
 * request belongs to the signed-in session, so a 401 ends it like a read does. Failures are
 * ApiErrors; what a screen says about them is domain/projects.ts.
 */
import { endpoints } from './endpoints';
import { ApiError } from './errors';
import { checkedBody, createSessionCaller, type HttpClientOptions } from './http';
import { mapMembership, mapProjectDeletionPreview, mapProjectDetails } from './map';
import type { AccountMembership, ProjectDeletionPreview, ProjectDetails } from './types';
import { isWireMembership, isWireProjectDeletionPreview, isWireProjectDetails, isWireProjectSharedConflict } from './wire';

export interface ProjectsClient {
  /** Any member: the project, the caller's role and what its plan allows. */
  get(projectId: string): Promise<ProjectDetails>;
  /**
   * Creates a project owned by the caller. 403 `plan_limit_exceeded` when the account owns as many
   * as its plan allows, 403 `email_unverified`, 400 on `name`, 429 with Retry-After.
   */
  create(name: string): Promise<AccountMembership>;
  /** Owner only. 400 on `name`. */
  rename(projectId: string, name: string): Promise<ProjectDetails>;
  /** Owner only: what `delete` would remove right now. */
  deletionPreview(projectId: string): Promise<ProjectDeletionPreview>;
  /**
   * Owner only: deletes the project with everything in it. 400 on `confirm_name` when it is not
   * the project's current name; ProjectSharedConflict (409) when it has other members and
   * `deleteShared` is false.
   */
  delete(projectId: string, confirmName: string, deleteShared: boolean): Promise<void>;
}

/** DELETE /projects/{id} refused with 409: these members (by email) use the project too. */
export class ProjectSharedConflict extends ApiError {
  constructor(
    err: ApiError,
    readonly otherMembers: string[],
  ) {
    super(err.status, err.path, err.message, err.code, err.field, err.retryAfterSec, err.body);
  }
}

export function createProjectsClient(options: HttpClientOptions = {}): ProjectsClient {
  const call = createSessionCaller(options);

  return {
    async get(projectId) {
      const path = endpoints.project(projectId);
      return mapProjectDetails(checkedBody(await call(path), path, isWireProjectDetails));
    },
    async create(name) {
      const path = endpoints.projects();
      return mapMembership(checkedBody(await call(path, { method: 'POST', json: { name } }), path, isWireMembership));
    },
    async rename(projectId, name) {
      const path = endpoints.project(projectId);
      return mapProjectDetails(checkedBody(await call(path, { method: 'PATCH', json: { name } }), path, isWireProjectDetails));
    },
    async deletionPreview(projectId) {
      const path = endpoints.projectDeletion(projectId);
      return mapProjectDeletionPreview(checkedBody(await call(path), path, isWireProjectDeletionPreview));
    },
    async delete(projectId, confirmName, deleteShared) {
      try {
        await call(endpoints.project(projectId), { method: 'DELETE', json: { confirm_name: confirmName, delete_shared: deleteShared } });
      } catch (err) {
        if (err instanceof ApiError && err.status === 409 && isWireProjectSharedConflict(err.body)) {
          throw new ProjectSharedConflict(err, [...err.body.other_members]);
        }
        throw err;
      }
    },
  };
}

/** The demo has no accounts (`capabilities.account` is false), so nothing calls this. */
export function createUnsupportedProjectsClient(): ProjectsClient {
  const no = (): Promise<never> => Promise.reject(new ApiError(0, 'fixture:projects', 'The demo can’t change projects', 'not_found'));
  return { get: no, create: no, rename: no, deletionPreview: no, delete: no };
}
