/// <reference types="vite/client" />

interface ImportMetaEnv {
  /**
   * "http" (default when unset or empty) or "fixture" (demo data; `npm run dev` via .env.development).
   * Exact lowercase; anything else fails `vite build` (src/config/env.ts) and app startup.
   */
  readonly VITE_API_MODE?: string;
  /** API origin/prefix for http mode, e.g. "https://app.zeroaggro.com". Empty = same origin. */
  readonly VITE_API_BASE_URL?: string;
  /**
   * Absolute http(s) URL of ZeroAggro Cloud (default https://app.zeroaggro.com), used only by the
   * Local Relay's "Back to Cloud" link. Whether the SPA runs on Cloud or a relay comes from
   * GET /api/v1/server, never from this URL.
   */
  readonly VITE_CLOUD_URL?: string;
}

interface ImportMeta {
  readonly env: ImportMetaEnv;
}
