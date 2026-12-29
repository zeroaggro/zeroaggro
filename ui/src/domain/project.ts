import type { Project, ProjectMember } from '../api/types';
import type { IconName } from '../components/icons';

/** A project with more than one member is shared; the UI marks it unmistakably. Unknown members: not shared. */
export function isShared(p: Pick<Project, 'members'>): boolean {
  return (p.members?.length ?? 0) > 1;
}

/** Whether the project's membership is known (the read API does not list members yet). */
export function hasMembers(p: Pick<Project, 'members'>): p is { members: NonNullable<Project['members']> } {
  return p.members !== null;
}

const PROJECT_ICONS: Record<NonNullable<NonNullable<Project['ui_meta']>['icon']>, IconName> = {
  home: 'ha',
  gamepad: 'gamepad',
  server: 'server',
};

export function projectIcon(p: Pick<Project, 'ui_meta'>): IconName {
  const k = p.ui_meta?.icon;
  return (k && PROJECT_ICONS[k]) || 'grid';
}

/** "1 node", "3 nodes". */
export const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;

/** "3 nodes · 9 sources"; the known counts only, '' when neither is known. */
export function projectBlurb(p: Pick<Project, 'node_count' | 'source_count'>): string {
  const parts: string[] = [];
  if (p.node_count !== null) parts.push(plural(p.node_count, 'node', 'nodes'));
  if (p.source_count !== null) parts.push(plural(p.source_count, 'source', 'sources'));
  return parts.join(' · ');
}

export function currentMember(p: Pick<Project, 'members'>): ProjectMember | null {
  return p.members?.find((m) => m.is_you) ?? null;
}
