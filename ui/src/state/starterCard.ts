/** Both create forms remember the last explicit choice on this browser. */
const KEY = 'zeroaggro.starterCard';

export function readStarterCard(): boolean {
  try {
    return globalThis.localStorage?.getItem(KEY) !== 'false';
  } catch {
    return true;
  }
}

export function rememberStarterCard(checked: boolean): void {
  try {
    globalThis.localStorage?.setItem(KEY, String(checked));
  } catch {
    // The form still owns its choice when storage is blocked.
  }
}
