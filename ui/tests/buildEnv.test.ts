import { describe, expect, it } from 'vitest';
import { DEFAULT_CLOUD_URL, resolveCloudUrl, validateBuildEnv } from '../src/config/env';

/** vite.config.ts runs validateBuildEnv on loadEnv(), so these are the rules that fail `vite build`. */
describe('build env validation', () => {
  it('defaults to http mode and the public Cloud URL', () => {
    expect(validateBuildEnv({})).toEqual({ apiMode: 'http', cloudUrl: DEFAULT_CLOUD_URL });
    expect(validateBuildEnv({ VITE_API_MODE: '', VITE_CLOUD_URL: '' })).toEqual({ apiMode: 'http', cloudUrl: 'https://app.zeroaggro.com' });
  });

  it('accepts the fixture mode and a custom Cloud URL', () => {
    expect(validateBuildEnv({ VITE_API_MODE: 'fixture', VITE_CLOUD_URL: 'http://cloud.lan:8080/' })).toEqual({
      apiMode: 'fixture', cloudUrl: 'http://cloud.lan:8080/',
    });
  });

  it('rejects any spelling other than exact lowercase', () => {
    for (const mode of ['HTTP', 'Fixture', 'fixtures', 'mock', ' http']) {
      expect(() => validateBuildEnv({ VITE_API_MODE: mode }), mode).toThrow(/VITE_API_MODE/);
    }
  });

  it('rejects a Cloud URL that is not an absolute http(s) URL', () => {
    for (const url of ['javascript:alert(1)', 'zeroaggro.com', '/cloud', 'ftp://zeroaggro.com']) {
      expect(() => validateBuildEnv({ VITE_CLOUD_URL: url }), url).toThrow(/VITE_CLOUD_URL/);
    }
    expect(resolveCloudUrl(undefined)).toBe(DEFAULT_CLOUD_URL);
  });

  it('reports every bad value at once', () => {
    expect(() => validateBuildEnv({ VITE_API_MODE: 'HTTP', VITE_CLOUD_URL: 'nope' })).toThrow(/VITE_API_MODE.*; .*VITE_CLOUD_URL/);
  });
});
