import { describe, expect, it } from 'vitest';
import TOKENS_CSS from '../src/styles/tokens.css?raw';

// WCAG 2.x contrast of the colour tokens in src/styles/tokens.css (#132, #136, #138). Small text needs 4.5:1 (AA).
// vite.config.ts lets this one file through vitest's CSS stub, so `?raw` returns its text.
const AA_TEXT = 4.5;
const AA_GRAPHIC = 3;

type Rgb = readonly [number, number, number];

/** The `--name: value` declarations of the one block whose selector is exactly `selector`. */
function themeBlock(selector: string): Map<string, string> {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const body = new RegExp(`(?:^|\\n)${escaped}\\s*\\{([^}]*)\\}`).exec(TOKENS_CSS)?.[1];
  if (body === undefined) throw new Error(`tokens.css has no block ${selector}`);
  const decls = [...body.matchAll(/--([\w-]+)\s*:\s*([^;]+);/g)];
  return new Map(decls.map(([, name = '', value = '']): [string, string] => [name, value.trim()]));
}

/** Resolves a token to a hex colour, following `var(--other)` references within the same theme. */
function color(theme: Map<string, string>, token: string): Rgb {
  const value = theme.get(token);
  if (value === undefined) throw new Error(`token --${token} is missing`);
  const ref = /^var\(--([\w-]+)\)$/.exec(value)?.[1];
  if (ref !== undefined) return color(theme, ref);
  const hex = /^#([0-9a-f]{6})$/i.exec(value)?.[1];
  if (hex === undefined) throw new Error(`token --${token} is not a hex colour or var(): ${value}`);
  const n = parseInt(hex, 16);
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
}

/** `color-mix(in srgb, top pct%, transparent)` painted over an opaque background. */
function tint(top: Rgb, pct: number, under: Rgb): Rgb {
  const p = pct / 100;
  const mix = (t: number, u: number) => Math.round(t * p + u * (1 - p));
  return [mix(top[0], under[0]), mix(top[1], under[1]), mix(top[2], under[2])];
}

function luminance([r, g, b]: Rgb): number {
  const lin = (c: number) => {
    const s = c / 255;
    return s <= 0.04045 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b);
}

function contrast(a: Rgb, b: Rgb): number {
  const [la, lb] = [luminance(a), luminance(b)];
  return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05);
}

const SURFACES = ['bg', 'bg-side', 'surface', 'surface-2', 'surface-3'] as const;
const WHITE: Rgb = [255, 255, 255];
/** Status colours: the base token paints fills, tints and icons, its `-text` partner paints text. */
const HUES = ['ok', 'crit', 'warn', 'info', 'shared'] as const;
const TEXT = ['fg', 'fg-2', 'fg-3', ...HUES.map((h) => `${h}-text`)];
/** The tints each hue's text sits on (color-mix percentages in base.css). */
const TINTS: Record<(typeof HUES)[number], readonly number[]> = {
  ok: [18, 16, 10], // count pills (.count.zero 16 %), .badge.on
  crit: [18, 10], // count pills, crit issue rows
  warn: [18, 10, 7], // count pills, .badge.warn, .conflict box
  info: [18, 10], // count pills, info badges
  shared: [22, 20, 12], // .avatar.b, .proj-av.shared, .scope.shared
};
// Solid fills under --bg text: the mobile tab bar counts (.tab .count with and without a state).
const BG_ON = ['fg-3', 'ok-text', 'crit-text', 'warn-text', 'info-text'];
// Solid fills under white text: .btn.danger-solid and the .dotn invitation badge.
const WHITE_ON = ['crit-solid', 'shared-solid'];

const THEMES = [
  ['light', ':root[data-theme="light"]'],
  ['dark', ':root, :root[data-theme="dark"]'],
] as const;

for (const [name, selector] of THEMES) {
  describe(`${name} theme text reaches WCAG AA (#132, #136, #138)`, () => {
    const theme = themeBlock(selector);

    for (const text of TEXT) {
      for (const bg of SURFACES) {
        it(`--${text} on --${bg}`, () => {
          expect(contrast(color(theme, text), color(theme, bg))).toBeGreaterThanOrEqual(AA_TEXT);
        });
      }
    }

    for (const hue of HUES) {
      for (const pct of TINTS[hue]) {
        for (const bg of SURFACES) {
          it(`--${hue}-text on --${hue} ${pct}% over --${bg}`, () => {
            const pill = tint(color(theme, hue), pct, color(theme, bg));
            expect(contrast(color(theme, `${hue}-text`), pill)).toBeGreaterThanOrEqual(AA_TEXT);
          });
        }
      }
    }

    for (const fill of BG_ON) {
      it(`--bg on a --${fill} fill`, () => {
        expect(contrast(color(theme, 'bg'), color(theme, fill))).toBeGreaterThanOrEqual(AA_TEXT);
      });
    }

    for (const fill of WHITE_ON) {
      it(`white on a --${fill} fill`, () => {
        expect(contrast(WHITE, color(theme, fill))).toBeGreaterThanOrEqual(AA_TEXT);
      });
    }

    // The four series of a chart are drawn on a card; the text that names them is never coloured.
    for (const slot of ['m0', 'm1', 'm2', 'm3']) {
      it(`--${slot} line on --surface`, () => {
        expect(contrast(color(theme, slot), color(theme, 'surface'))).toBeGreaterThanOrEqual(AA_GRAPHIC);
      });
    }
  });
}
