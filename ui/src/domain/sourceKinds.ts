import type { SourceType } from '../api/types';
import type { IconName } from '../components/icons';

export interface SourceKindInfo {
  label: string;
  icon: IconName;
}

export const SOURCE_KINDS: Record<SourceType, SourceKindInfo> = {
  agent: { label: 'agent', icon: 'agent' },
  github: { label: 'github', icon: 'github' },
  heartbeat: { label: 'heartbeat', icon: 'heartbeat' },
  imap: { label: 'imap-local', icon: 'imap' },
  http: { label: 'http', icon: 'http' },
  home_assistant: { label: 'home-assistant', icon: 'ha' },
  ping: { label: 'ping', icon: 'ping' },
};

/** Source kinds offered in the Standing Issues source filter, in mockup order. */
export const FILTERABLE_SOURCE_KINDS: readonly SourceType[] = ['agent', 'github', 'heartbeat', 'imap', 'http', 'home_assistant'];

export function sourceKindInfo(type: SourceType | null | undefined): SourceKindInfo {
  return (type && SOURCE_KINDS[type]) || { label: 'source', icon: 'sources' };
}
