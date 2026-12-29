import { describe, expect, it } from 'vitest';

// Text must use the AA-safe `-text` partner of a status colour; the base token is for fills, tints and icons
// (#136, #138; the ratios are checked in tokenContrast.test.ts). This test finds base tokens used as text.
// vite.config.ts lets the stylesheets through vitest's CSS stub, so `?raw` returns their text.
const SOURCES: Record<string, string> = {
  ...import.meta.glob<string>('../src/styles/base.css', { query: '?raw', import: 'default', eager: true }),
  ...import.meta.glob<string>('../src/**/*.vue', { query: '?raw', import: 'default', eager: true }),
};

/** Base colour tokens that fail 4.5:1 as text, plus the variables that carry them (`--state`, `--c`). */
const BASE = 'ok|crit|warn|info|shared|state|c';
const BASE_AS_COLOR = new RegExp(`(?:^|[;{\\s])color\\s*:\\s*var\\(--(?:${BASE})[,)]`);
/** Template forms: Tailwind `text-[var(--x)]`, `text-[color:var(--x)]`, `text-(--x)`, and inline `color:` styles. */
const BASE_IN_TEMPLATE = new RegExp(
  `text-(?:\\[(?:color:)?var\\(--(?:${BASE})\\)\\]|\\(--(?:${BASE})\\))|(?:^|[\\s;"'{])color\\s*:\\s*['"]?var\\(--(?:${BASE})[,)]`,
);
/** Selectors that colour only an icon (Icon renders `.ic` with currentColor), never text. */
const ICON_ONLY = /(?:\.ic|\.icon-btn(?::hover)?|\.sent-ic\.[\w-]+)$/;

type Hit = { file: string; selector: string };

/** Rules in `css` that set `color` to a base token on a selector that is not icon-only. */
function baseTextRules(file: string, css: string): Hit[] {
  const hits: Hit[] = [];
  for (const [, selectors = '', body = ''] of css.replace(/\/\*[\s\S]*?\*\//g, '').matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
    if (!BASE_AS_COLOR.test(body)) continue;
    for (const selector of selectors.split(',').map((s) => s.trim())) {
      if (!ICON_ONLY.test(selector)) hits.push({ file, selector });
    }
  }
  return hits;
}

function styleOf(file: string, source: string): string {
  if (file.endsWith('.css')) return source;
  return [...source.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/g)].map((m) => m[1] ?? '').join('\n');
}

describe('status colours as text', () => {
  it('reads the stylesheet and the components', () => {
    expect(Object.keys(SOURCES).some((f) => f.endsWith('base.css'))).toBe(true);
    expect(Object.keys(SOURCES).filter((f) => f.endsWith('.vue')).length).toBeGreaterThan(10);
    expect(SOURCES['../src/styles/base.css']).toContain('--ok');
  });

  it('flags a planted base-token text rule and ignores icon rules', () => {
    const css = '.x .ic { color: var(--crit); } .err { gap: 2px; color: var(--crit); } .y { background-color: var(--ok); }';
    expect(baseTextRules('t.css', css)).toEqual([{ file: 't.css', selector: '.err' }]);
  });

  it('finds base-token text inside @media, multi-line rules and grouped selectors', () => {
    const css = '@media (max-width: 760px) {\n  .a .ic,\n  .b > span {\n    gap: 2px;\n    color:var(--warn, red);\n  }\n}';
    expect(baseTextRules('t.css', styleOf('t.vue', `<template/><style scoped>${css}</style>`))).toEqual([
      { file: 't.css', selector: '.b > span' },
    ]);
  });

  it('flags base-token text in template classes and inline styles', () => {
    for (const bad of ['<b class="text-[var(--crit)]">', '<b class="text-(--ok)">', '<b class="text-[color:var(--warn)]">',
      '<b style="color: var(--info)">', `<b :style="{ color: 'var(--shared)' }">`]) {
      expect(BASE_IN_TEMPLATE.test(bad), bad).toBe(true);
    }
    expect(BASE_IN_TEMPLATE.test('<b class="text-[var(--crit-text)]" style="background-color: var(--ok)">')).toBe(false);
  });

  it('no stylesheet rule colours text with a base status token', () => {
    const hits = Object.entries(SOURCES).flatMap(([file, src]) => baseTextRules(file, styleOf(file, src)));
    expect(hits).toEqual([]);
  });

  it('no template colours text with a base status token', () => {
    const hits = Object.entries(SOURCES)
      .filter(([file, src]) => file.endsWith('.vue') && BASE_IN_TEMPLATE.test(src.replace(/<style[^>]*>[\s\S]*?<\/style>/g, '')))
      .map(([file]) => file);
    expect(hits).toEqual([]);
  });
});
