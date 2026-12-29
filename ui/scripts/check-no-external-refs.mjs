#!/usr/bin/env node
/**
 * Fails (exit 1) when the built SPA would load any asset from another origin.
 *
 * DSGVO rule: the dashboard makes zero third-party requests. This scans dist/ for external
 * http(s):// or protocol-relative (//host) ASSET references:
 *   - HTML: src / href / poster / action / data attributes, every srcset candidate,
 *           <meta http-equiv="refresh"> content URLs, plus inline <style>/<script>
 *   - CSS (.css files and <style> blocks): ANY http(s):// or //host outside comments and data:
 *           URIs. CSS has no inert text, so url(), @import, image-set() etc. need no enumeration.
 *   - JS:   import(...), static `import ... from`, new URL(..., import.meta.url), fetch(...),
 *           new Request(...), importScripts(...), new Worker/SharedWorker/EventSource/WebSocket(...),
 *           sendBeacon(...), .src/.href assignments, setAttribute("src"|"href"|…, ...), and the
 *           HTML forms above inside HTML strings
 *   - Web manifest: start_url, scope, icons/screenshots/shortcuts URLs
 *   - SVG: href / xlink:href and url(...)
 * Inert strings (the SVG/XLink namespaces, demo URLs shown as text) are not references and
 * are not flagged.
 *
 * Out of scope for a static scan: URLs held in variables or built at runtime
 * (e.g. `const u = "https://…"; import(u)`). Code review covers those.
 *
 * Usage: node scripts/check-no-external-refs.mjs [dist-dir]
 */
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { extname, join, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const EXT = String.raw`(?:https?:)?\/\/[^\s"'\`)<>]+`;
const Q = String.raw`["'\`]`;

const HTML_ATTR = new RegExp(String.raw`\b(?:src|href|srcset|poster|action|data|formaction)\s*=\s*\\?["']?\s*(${EXT})`, 'gi');
/** Whole srcset value (optionally inside a JS string, hence the optional backslash before the quote). */
const SRCSET = /\bsrcset\s*=\s*\\?(["'])([^"']*)/gi;
const META_TAG = /<meta\b[^>]*>/gi;
const META_REFRESH = /http-equiv\s*=\s*\\?["']?\s*refresh/i;
/** Quoted or unquoted content value (`content=0;url=https://…` is valid HTML). */
const META_CONTENT_URL = new RegExp(String.raw`\bcontent\s*=\s*\\?["']?[^"'>]*?\burl\s*=\s*['"]?\s*(${EXT})`, 'i');
/** Used where text cannot be inert (CSS). Any absolute or protocol-relative URL with a host (name, IPv4 or bracketed IPv6 literal). */
const ANY_URL = /(?:https?:)?\/\/(?:[a-z0-9][a-z0-9.-]*|\[[0-9a-f:.]+\])(?::\d+)?[^\s"'`)<>]*/gi;
const STYLE_BLOCK = /<style\b[^>]*>([\s\S]*?)<\/style>/gi;
const CSS_RULES = [
  new RegExp(String.raw`url\(\s*["']?\s*(${EXT})`, 'gi'),
  new RegExp(String.raw`@import\s+(?:url\(\s*)?["']?\s*(${EXT})`, 'gi'),
];
const JS_RULES = [
  new RegExp(String.raw`\bimport\s*\(\s*${Q}(${EXT})`, 'g'),
  new RegExp(String.raw`\bimport\s*(?:[\w*{}\s,$]+\s*from\s*)?${Q}(${EXT})`, 'g'),
  new RegExp(String.raw`\bnew\s+URL\s*\(\s*${Q}(${EXT})${Q}\s*,\s*import\.meta\.url`, 'g'),
  new RegExp(String.raw`\bfetch\s*\(\s*${Q}(${EXT})`, 'g'),
  new RegExp(String.raw`\bimportScripts\s*\(\s*${Q}(${EXT})`, 'g'),
  new RegExp(String.raw`\bnew\s+(?:Worker|SharedWorker|EventSource)\s*\(\s*${Q}(${EXT})`, 'g'),
  new RegExp(String.raw`\bnew\s+WebSocket\s*\(\s*${Q}((?:wss?:)?\/\/[^\s"'\`)]+)`, 'g'),
  new RegExp(String.raw`\bsendBeacon\s*\(\s*${Q}(${EXT})`, 'g'),
  new RegExp(String.raw`\.(?:src|href)\s*=\s*${Q}(${EXT})`, 'g'),
  new RegExp(String.raw`\.setAttribute(?:NS)?\s*\(\s*(?:[^,]*,\s*)??${Q}(?:src|href|srcset|poster|action|data|formaction|xlink:href)${Q}\s*,\s*${Q}(${EXT})`, 'g'),
  new RegExp(String.raw`\bnew\s+Request\s*\(\s*${Q}(${EXT})`, 'g'),
];
const MANIFEST_KEYS = ['start_url', 'scope', 'id'];

function lineOf(text, index) {
  let line = 1;
  for (let i = 0; i < index; i++) if (text.charCodeAt(i) === 10) line++;
  return line;
}

/** Collects refs for one file; several rules can hit the same URL, so each position is reported once. */
function collector(file, out) {
  const seen = new Set();
  return (text, index, kind, url) => {
    if (seen.has(index)) return;
    seen.add(index);
    out.push({ file, line: lineOf(text, index), kind, url });
  };
}

function scanRules(rules, text, kind, push) {
  for (const re of rules) {
    re.lastIndex = 0;
    let m;
    while ((m = re.exec(text))) push(text, m.index + m[0].lastIndexOf(m[1]), kind, m[1]);
  }
}

/** Every srcset candidate ("a.png 1x, https://cdn/b.png 2x"), not only the first. */
function scanSrcset(text, kind, push) {
  SRCSET.lastIndex = 0;
  let m;
  while ((m = SRCSET.exec(text))) {
    let offset = m.index + m[0].length - m[2].length;
    for (const candidate of m[2].split(',')) {
      const url = candidate.trim().split(/\s+/)[0] ?? '';
      if (new RegExp(`^${EXT}$`).test(url)) push(text, offset + candidate.indexOf(url), kind, url);
      offset += candidate.length + 1;
    }
  }
}

/** <meta http-equiv="refresh" content="0;url=https://…"> navigates away on load. */
function scanMetaRefresh(text, kind, push) {
  META_TAG.lastIndex = 0;
  let m;
  while ((m = META_TAG.exec(text))) {
    if (!META_REFRESH.test(m[0])) continue;
    const c = META_CONTENT_URL.exec(m[0]);
    if (c) push(text, m.index + c.index + c[0].lastIndexOf(c[1]), kind, c[1]);
  }
}

/** Blanks comments and data: URIs (inert, e.g. inline SVG xmlns) while keeping offsets and lines. */
function maskCss(css) {
  const blank = (s) => s.replace(/[^\n]/g, ' ');
  return css
    .replace(/\/\*[\s\S]*?\*\//g, blank)
    .replace(/url\(\s*(["']?)data:[\s\S]*?\1\s*\)/gi, blank);
}

/** CSS has no inert text: any URL with a host outside comments and data: URIs is a request. */
function scanCss(css, kind, push, base = 0, fullText = css) {
  const masked = maskCss(css);
  ANY_URL.lastIndex = 0;
  let m;
  while ((m = ANY_URL.exec(masked))) push(fullText, base + m.index, kind, m[0]);
}

function scanStyleBlocks(text, kind, push) {
  STYLE_BLOCK.lastIndex = 0;
  let m;
  while ((m = STYLE_BLOCK.exec(text))) scanCss(m[1], kind, push, m.index + m[0].indexOf(m[1]), text);
}

/** HTML attribute forms, also used for HTML inside JS strings. */
function scanHtml(text, kind, push) {
  scanRules([HTML_ATTR], text, kind, push);
  scanSrcset(text, kind, push);
  scanMetaRefresh(text, kind, push);
}

const isExternal = (u) => typeof u === 'string' && /^(?:[a-z][a-z0-9+.-]*:)?\/\//i.test(u.trim()) && !/^data:/i.test(u.trim());

function scanManifest(file, text, out) {
  let json;
  try {
    json = JSON.parse(text);
  } catch {
    out.push({ file, line: 1, kind: 'manifest', url: '(invalid JSON)' });
    return;
  }
  for (const k of MANIFEST_KEYS) if (isExternal(json[k])) out.push({ file, line: 1, kind: `manifest.${k}`, url: json[k] });
  for (const list of ['icons', 'screenshots']) {
    for (const it of Array.isArray(json[list]) ? json[list] : []) {
      if (isExternal(it?.src)) out.push({ file, line: 1, kind: `manifest.${list}`, url: it.src });
    }
  }
  for (const sc of Array.isArray(json.shortcuts) ? json.shortcuts : []) {
    if (isExternal(sc?.url)) out.push({ file, line: 1, kind: 'manifest.shortcuts', url: sc.url });
    for (const ic of Array.isArray(sc?.icons) ? sc.icons : []) {
      if (isExternal(ic?.src)) out.push({ file, line: 1, kind: 'manifest.shortcuts', url: ic.src });
    }
  }
}

/**
 * Returns every external asset reference in one file.
 * @param {string} file path (only the extension matters)
 * @param {string} text file contents
 */
export function findExternalRefs(file, text) {
  const out = [];
  const push = collector(file, out);
  const ext = extname(file).toLowerCase();
  if (ext === '.html' || ext === '.htm') {
    scanHtml(text, 'html', push);
    scanStyleBlocks(text, 'css', push);
    scanRules(CSS_RULES, text, 'css', push);
    scanRules(JS_RULES, text, 'js', push);
  } else if (ext === '.css') {
    scanCss(text, 'css', push);
  } else if (ext === '.js' || ext === '.mjs' || ext === '.cjs') {
    scanRules(JS_RULES, text, 'js', push);
    scanHtml(text, 'js-html', push);
  } else if (ext === '.webmanifest' || file.endsWith('manifest.json')) {
    scanManifest(file, text, out);
  } else if (ext === '.svg') {
    scanRules([new RegExp(String.raw`\b(?:xlink:)?href\s*=\s*["']\s*(${EXT})`, 'gi')], text, 'svg', push);
    scanRules(CSS_RULES, text, 'svg', push);
  }
  return out;
}

const TEXT_EXT = new Set(['.html', '.htm', '.css', '.js', '.mjs', '.cjs', '.webmanifest', '.json', '.svg']);

function walk(dir) {
  const files = [];
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) files.push(...walk(p));
    else if (TEXT_EXT.has(extname(name).toLowerCase())) files.push(p);
  }
  return files;
}

/** Scans a directory tree; returns { files, refs }. */
export function checkDir(dir) {
  const files = walk(dir);
  const refs = files.flatMap((f) => findExternalRefs(relative(dir, f).replaceAll('\\', '/'), readFileSync(f, 'utf8')));
  return { files: files.length, refs };
}

function main() {
  const dir = resolve(process.argv[2] ?? 'dist');
  let stat;
  try {
    stat = statSync(dir);
  } catch {
    stat = null;
  }
  if (!stat?.isDirectory()) {
    console.error(`check-no-external-refs: ${dir} does not exist (run vite build first)`);
    process.exit(2);
  }
  const { files, refs } = checkDir(dir);
  if (refs.length) {
    console.error(`check-no-external-refs: FAIL — ${refs.length} external asset reference(s) in ${dir}:`);
    for (const r of refs) console.error(`  ${r.file}:${r.line} [${r.kind}] ${r.url}`);
    process.exit(1);
  }
  console.log(`check-no-external-refs: OK — scanned ${files} files in ${relative(process.cwd(), dir) || '.'}, 0 external asset references`);
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main();
