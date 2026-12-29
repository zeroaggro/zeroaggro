/** Typed data hooks over the shared query cache. Components use these, never the client directly. */
import { computed, type ComputedRef, type MaybeRefOrGetter, toValue } from 'vue';
import type {
  Account,
  ConnectionStatus,
  Issue,
  Node,
  NodeMetrics,
  Passkey,
  PendingInvitation,
  Project,
  ProjectDetails,
  ReceivedInvitation,
  SeriesWindow,
  Sink,
  Source,
  TeamMember,
} from '../api/types';
import { encodeSeriesWindow } from '../domain/analyticsQuery';
import { useApi, useApiContext } from '../composables/useApi';
import { useSessionCall } from '../composables/useSessionCall';
import { applyAndInvalidate, useQuery, type QueryResult } from './cache';

type Id = MaybeRefOrGetter<string | null | undefined>;

export function useProjects(): ComputedRef<QueryResult<Project[]>> {
  const api = useApi();
  return useQuery(() => ({ key: 'projects', fetch: () => api.listProjects() }));
}

/** Shows a created, renamed or deleted project in the project list at once, then refetches everything. */
export function updateProjects(change: (projects: Project[]) => Project[]): void {
  applyAndInvalidate<Project[]>('projects', change);
}

/**
 * One cloud project with the caller's role, its plan and limits (#249). Never runs without
 * `capabilities.account`; a server from before it answers 404, so callers treat it as optional.
 */
export function useProjectDetails(projectId: Id): ComputedRef<QueryResult<ProjectDetails>> {
  const { projects, capabilities } = useApiContext();
  return useQuery(() => {
    const id = toValue(projectId);
    return id && capabilities.account ? { key: `project:${id}`, fetch: () => projects.get(id) } : null;
  });
}

export function useOpenIssues(projectId: Id): ComputedRef<QueryResult<Issue[]>> {
  const api = useApi();
  return useQuery(() => {
    const id = toValue(projectId);
    return id ? { key: `issues:open:${id}`, fetch: () => api.listIssues(id, 'open') } : null;
  });
}

export function useResolvedIssues(projectId: Id): ComputedRef<QueryResult<Issue[]>> {
  const api = useApi();
  return useQuery(() => {
    const id = toValue(projectId);
    return id ? { key: `issues:resolved:${id}`, fetch: () => api.listIssues(id, 'resolved') } : null;
  });
}

/** Open issues for several projects at once (project menu counts). */
export function useOpenIssuesByProject(projectIds: MaybeRefOrGetter<string[]>): ComputedRef<QueryResult<Record<string, Issue[]>>> {
  const api = useApi();
  return useQuery(() => {
    const ids = toValue(projectIds);
    if (!ids.length) return null;
    return {
      key: `issues:open-by-project:${ids.join(',')}`,
      fetch: async () => {
        const lists = await Promise.all(ids.map((id) => api.listIssues(id, 'open')));
        return Object.fromEntries(ids.map((id, i) => [id, lists[i]!]));
      },
    };
  });
}

export function useSources(projectId: Id): ComputedRef<QueryResult<Source[]>> {
  const api = useApi();
  return useQuery(() => {
    const id = toValue(projectId);
    return id ? { key: `sources:${id}`, fetch: () => api.listSources(id) } : null;
  });
}

/** A deleted device leaves the list at once, so nothing on screen asks for its metrics again. */
export function dropNode(projectId: string, nodeId: string): void {
  applyAndInvalidate<Node[]>(`nodes:${projectId}`, (list) => list.filter((n) => n.id !== nodeId));
}

export function useNodes(projectId: Id): ComputedRef<QueryResult<Node[]>> {
  const api = useApi();
  return useQuery(() => {
    const id = toValue(projectId);
    return id ? { key: `nodes:${id}`, fetch: () => api.listNodes(id) } : null;
  });
}

/** A device's metrics over a window; null waits. The answer is dropped once nothing shows it: every zoom step is another window. */
export function useNodeMetrics(projectId: Id, nodeId: Id, window: MaybeRefOrGetter<SeriesWindow | null>): ComputedRef<QueryResult<NodeMetrics>> {
  const api = useApi();
  return useQuery(() => {
    const p = toValue(projectId);
    const n = toValue(nodeId);
    const w = toValue(window);
    return p && n && w ? { key: `metrics:${p}:${n}:${encodeSeriesWindow(w)}`, transient: true, fetch: () => api.getNodeMetrics(p, n, w) } : null;
  });
}

/** The cloud's sinks, or the ones in the relay's config file; whichever the server has. */
export function useSinks(projectId: Id): ComputedRef<QueryResult<Sink[]>> {
  const { client: api, capabilities } = useApiContext();
  return useQuery(() => {
    const id = toValue(projectId);
    if (!id || !(capabilities.sinks || capabilities.relaySinks)) return null;
    return { key: `sinks:${id}`, fetch: () => (capabilities.relaySinks ? api.listRelaySinks(id) : api.listSinks(id)) };
  });
}

/** Sinks of several projects (cross-project route isolation hints on Sinks & Routing). Cloud only. */
export function useSinksByProject(projectIds: MaybeRefOrGetter<string[]>): ComputedRef<QueryResult<Record<string, Sink[]>>> {
  const { client: api, capabilities } = useApiContext();
  return useQuery(() => {
    const ids = toValue(projectIds);
    if (!ids.length || !capabilities.sinks) return null;
    return {
      key: `sinks-by-project:${ids.join(',')}`,
      fetch: async () => {
        const lists = await Promise.all(ids.map((id) => api.listSinks(id)));
        return Object.fromEntries(ids.map((id, i) => [id, lists[i]!]));
      },
    };
  });
}

/** Never runs without `capabilities.connectionEndpoint`; useConnection derives it locally then. */
export function useConnectionStatus(): ComputedRef<QueryResult<ConnectionStatus>> {
  const { client: api, capabilities } = useApiContext();
  return useQuery(() => (capabilities.connectionEndpoint ? { key: 'connection', fetch: () => api.getConnectionStatus() } : null));
}

/** The signed-in cloud account (GET /api/v1/me). Never runs without `capabilities.account`. */
export function useAccount(): ComputedRef<QueryResult<Account>> {
  const { client: api, capabilities } = useApiContext();
  return useQuery(() => (capabilities.account ? { key: 'account', fetch: () => api.getAccount() } : null));
}

/**
 * The signed-in account's passkeys (#238, cloud with passkeys). A 401 is reported to the session
 * like every read. Never runs without `capabilities.account` and `capabilities.passkeys`.
 */
export function usePasskeys(): ComputedRef<QueryResult<Passkey[]>> {
  const { passkeys, capabilities } = useApiContext();
  const sessionCall = useSessionCall();
  return useQuery(() =>
    capabilities.account && capabilities.passkeys ? { key: 'passkeys', fetch: () => sessionCall(() => passkeys.list()) } : null,
  );
}

/** The project's members (cloud). Never runs without `capabilities.account`. */
export function useMembers(projectId: Id): ComputedRef<QueryResult<TeamMember[]>> {
  const { team, capabilities } = useApiContext();
  return useQuery(() => {
    const id = toValue(projectId);
    return id && capabilities.account ? { key: `members:${id}`, fetch: () => team.listMembers(id) } : null;
  });
}

/**
 * The project's pending invitations (cloud). Owners only: pass `isOwner` false for other roles,
 * whom the server answers 403. Never runs without `capabilities.account`.
 */
export function usePendingInvitations(projectId: Id, isOwner: MaybeRefOrGetter<boolean>): ComputedRef<QueryResult<PendingInvitation[]>> {
  const { team, capabilities } = useApiContext();
  return useQuery(() => {
    const id = toValue(projectId);
    return id && toValue(isOwner) && capabilities.account ? { key: `invitations:${id}`, fetch: () => team.listInvitations(id) } : null;
  });
}

/** The invitations waiting for the signed-in user (cloud). Never runs without `capabilities.account`. */
export function useMyInvitations(): ComputedRef<QueryResult<ReceivedInvitation[]>> {
  const { team, capabilities } = useApiContext();
  return useQuery(() => (capabilities.account ? { key: 'my-invitations', fetch: () => team.listMyInvitations() } : null));
}

/** Convenience: the currently selected project object. */
export function useProject(projectId: Id): ComputedRef<Project | null> {
  const projects = useProjects();
  return computed(() => projects.value.data?.find((p) => p.id === toValue(projectId)) ?? null);
}
