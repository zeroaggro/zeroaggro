/**
 * Build-time configuration (VITE_API_MODE, VITE_CLOUD_URL). Pure, so vite.config.ts can fail the
 * build on a bad value and the app and tests apply exactly the same rules.
 */
import { safeHttpUrl } from '../domain/format';

export type ApiMode = 'fixture' | 'http';

export const DEFAULT_CLOUD_URL = 'https://app.zeroaggro.com';

/**
 * Parses VITE_API_MODE. Unset or empty means http (the embedded production build).
 * Exact lowercase values only: the fixture-exclusion guard in createApi() compares the raw value
 * statically (a function call would defeat tree-shaking), so any other spelling such as "HTTP"
 * is rejected here instead of silently bundling or dropping the fixtures.
 */
export function resolveApiMode(raw: string | undefined): ApiMode {
  if (raw === undefined || raw === '' || raw === 'http') return 'http';
  if (raw === 'fixture') return 'fixture';
  throw new Error(`Unknown VITE_API_MODE "${raw}" (expected exactly "http" or "fixture", lowercase)`);
}

/** Parses VITE_CLOUD_URL: unset or empty means https://app.zeroaggro.com; anything but an absolute http(s) URL throws. */
export function resolveCloudUrl(raw: string | undefined): string {
  if (raw === undefined || raw === '') return DEFAULT_CLOUD_URL;
  const safe = safeHttpUrl(raw);
  if (!safe) throw new Error(`Invalid VITE_CLOUD_URL "${raw}" (expected an absolute http(s) URL)`);
  return safe;
}

export interface BuildEnv {
  apiMode: ApiMode;
  cloudUrl: string;
}

/** Validates the build env; throws with every problem so a bad value fails `vite build`. */
export function validateBuildEnv(env: Record<string, string | undefined>): BuildEnv {
  const errors: string[] = [];
  let apiMode: ApiMode = 'http';
  let cloudUrl = DEFAULT_CLOUD_URL;
  try {
    apiMode = resolveApiMode(env.VITE_API_MODE);
  } catch (e) {
    errors.push((e as Error).message);
  }
  try {
    cloudUrl = resolveCloudUrl(env.VITE_CLOUD_URL);
  } catch (e) {
    errors.push((e as Error).message);
  }
  if (errors.length) throw new Error(errors.join('; '));
  return { apiMode, cloudUrl };
}
