import type { ServerKind } from '../api/auth';
import type { ConnectionMode, ConnectionStatus } from '../api/types';
import type { IconName } from '../components/icons';
import { hostOf, safeHttpUrl } from './format';

export interface ConnectionDisplay {
  mode: ConnectionMode;
  /** Pill modifier class: '' | 'offline' | 'relay'. */
  cls: '' | 'offline' | 'relay';
  icon: IconName;
  long: string;
  sub: string;
  short: string;
  /** Host the relay answers on (e.g. "192.168.1.50"), or ''. */
  relayHost: string;
}

/** Maps a connection status (or a failed status call, which means Cloud is unreachable) to the pill. */
export function connectionDisplay(status: ConnectionStatus | null | undefined, failed = false): ConnectionDisplay {
  const mode: ConnectionMode = failed ? 'cloud_offline' : (status?.mode ?? 'cloud');
  const relayHost = hostOf(status?.relay_url);
  switch (mode) {
    case 'cloud_offline':
      return { mode, cls: 'offline', icon: 'cloud-off', long: 'Cloud Offline', sub: relayHost ? 'Switch to Local Relay' : 'Reconnecting…', short: 'Offline', relayHost };
    case 'relay':
      return { mode, cls: 'relay', icon: 'lan', long: 'Local Relay · LAN Mode', sub: relayHost || 'LAN', short: 'LAN', relayHost };
    default:
      return { mode, cls: '', icon: 'cloud', long: status?.region ? `Cloud · ${status.region}` : 'Cloud', sub: 'Healthy', short: 'Cloud', relayHost };
  }
}

/**
 * http mode has no connection endpoint, so the state comes from the receiver that serves the SPA
 * (GET /api/v1/server `kind`): the Cloud is Cloud (Offline when the API is unreachable at the
 * network level); a Local Relay is LAN Mode, and the page origin is the relay URL. Before the
 * server info is known (`null`) it counts as Cloud.
 */
export function localConnectionStatus(kind: ServerKind | null, pageOrigin: string, networkFailure: boolean): ConnectionStatus {
  if (kind === 'relay') return { mode: 'relay', region: null, relay_url: safeHttpUrl(pageOrigin), cached_at: null };
  return { mode: networkFailure ? 'cloud_offline' : 'cloud', region: null, relay_url: null, cached_at: null };
}

/** Demo-only cycle order of the mockup's pill: Cloud → Offline → LAN → Cloud. */
export function nextDemoMode(mode: ConnectionMode): ConnectionMode {
  return mode === 'cloud' ? 'cloud_offline' : mode === 'cloud_offline' ? 'relay' : 'cloud';
}
