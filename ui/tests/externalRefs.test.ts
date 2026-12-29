import { describe, expect, it } from 'vitest';
import { findExternalRefs } from '../scripts/check-no-external-refs.mjs';

describe('check-no-external-refs', () => {
  it('catches a planted CDN script tag in HTML', () => {
    const refs = findExternalRefs('index.html', '<html><head>\n<script src="https://cdn.example.com/lib.js"></script></head></html>');
    expect(refs).toEqual([{ file: 'index.html', line: 2, kind: 'html', url: 'https://cdn.example.com/lib.js' }]);
  });

  it('catches a Google Fonts url() and @import in CSS', () => {
    const css = '@import url("https://fonts.googleapis.com/css2?family=Inter");\n@font-face{src:url(https://fonts.gstatic.com/s/inter.woff2)}';
    const urls = findExternalRefs('assets/app.css', css).map((r) => r.url);
    expect(urls).toContain('https://fonts.gstatic.com/s/inter.woff2');
    expect(urls).toContain('https://fonts.googleapis.com/css2?family=Inter');
  });

  it('catches protocol-relative links, HTML stylesheet links and inline styles', () => {
    const html = '<link rel="stylesheet" href="//cdn.example/x.css"><style>body{background:url(http://img.example/a.png)}</style>';
    expect(findExternalRefs('index.html', html).map((r) => r.url)).toEqual(['//cdn.example/x.css', 'http://img.example/a.png']);
  });

  it('catches JS module imports, asset URLs and fetches of http URLs', () => {
    const js = [
      'const m = await import("https://esm.example/m.js");',
      'import x from "https://esm.example/x.js";',
      'const u = new URL("https://cdn.example/w.wasm", import.meta.url);',
      'fetch("https://tracker.example/p")',
      'new Worker(`https://cdn.example/w.js`)',
      'el.src="https://cdn.example/i.png"',
    ].join('\n');
    expect(findExternalRefs('assets/index.js', js).map((r) => r.url)).toEqual([
      'https://esm.example/m.js',
      'https://esm.example/x.js',
      'https://cdn.example/w.wasm',
      'https://tracker.example/p',
      'https://cdn.example/w.js',
      'https://cdn.example/i.png',
    ]);
  });

  it('catches external manifest icons and start_url', () => {
    const manifest = JSON.stringify({ start_url: 'https://evil.example/', icons: [{ src: 'https://cdn.example/i.png' }, { src: 'icon.svg' }] });
    expect(findExternalRefs('manifest.webmanifest', manifest).map((r) => r.kind)).toEqual(['manifest.start_url', 'manifest.icons']);
  });

  it('checks every srcset candidate, in HTML and in HTML strings inside JS', () => {
    const html = '<img src="a.png" srcset="a.png 1x, https://cdn.example/b.png 2x, //cdn.example/c.png 3x">';
    expect(findExternalRefs('index.html', html).map((r) => r.url)).toEqual(['https://cdn.example/b.png', '//cdn.example/c.png']);
    const js = 'const t=`<img srcset=\\"./a.png 1x, https://cdn.example/b.png 2x\\">`;';
    expect(findExternalRefs('assets/index.js', js).map((r) => r.url)).toEqual(['https://cdn.example/b.png']);
  });

  it('flags any URL in CSS outside comments, e.g. image-set(), and in <style> blocks', () => {
    const css = '/* (c) https://tailwindcss.com */\n.a{background:image-set("https://cdn.example/a.png" 1x, "//cdn.example/b.png" 2x)}';
    expect(findExternalRefs('assets/app.css', css)).toEqual([
      { file: 'assets/app.css', line: 2, kind: 'css', url: 'https://cdn.example/a.png' },
      { file: 'assets/app.css', line: 2, kind: 'css', url: '//cdn.example/b.png' },
    ]);
    const html = '<style>/* https://ok.example */ .b{mask:image-set("https://cdn.example/m.svg" 1x)}</style>';
    expect(findExternalRefs('index.html', html).map((r) => r.url)).toEqual(['https://cdn.example/m.svg']);
    const dataUri = `.c{background:url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg'/%3E")}`;
    expect(findExternalRefs('assets/app.css', dataUri)).toEqual([]);
  });

  it('flags meta refresh redirects in either attribute order', () => {
    expect(findExternalRefs('index.html', '<meta http-equiv="refresh" content="0;url=https://evil.example/">').map((r) => r.url)).toEqual(['https://evil.example/']);
    expect(findExternalRefs('index.html', "<meta content='5; URL=//evil.example/x' http-equiv='Refresh'>").map((r) => r.url)).toEqual(['//evil.example/x']);
    expect(findExternalRefs('index.html', '<meta http-equiv="refresh" content="30">')).toEqual([]);
  });

  it('flags unquoted meta refresh content URLs', () => {
    expect(findExternalRefs('index.html', '<meta http-equiv=refresh content=0;url=https://evil.example/x>').map((r) => r.url)).toEqual(['https://evil.example/x']);
    expect(findExternalRefs('index.html', '<meta content=5;URL=//evil.example/y http-equiv=Refresh>').map((r) => r.url)).toEqual(['//evil.example/y']);
    expect(findExternalRefs('index.html', '<meta http-equiv=refresh content=30>')).toEqual([]);
  });

  it('flags IPv6-literal hosts in CSS', () => {
    const css = '.a{background:url(//[2001:db8::1]/x.png)}\n.b{background:url("https://[::1]:8443/y.png")}';
    expect(findExternalRefs('assets/app.css', css).map((r) => r.url)).toEqual(['//[2001:db8::1]/x.png', 'https://[::1]:8443/y.png']);
  });

  it('flags setAttribute and new Request with external URLs', () => {
    const js = [
      'img.setAttribute("src", "https://cdn.example/i.png");',
      "link.setAttribute('href','//cdn.example/x.css');",
      'use.setAttributeNS(xlinkNS, "xlink:href", "https://cdn.example/s.svg#i");',
      'fetch(new Request("https://tracker.example/p"));',
      'el.setAttribute("title", "https://shown.example/as-text");',
    ].join('\n');
    expect(findExternalRefs('assets/index.js', js).map((r) => r.url)).toEqual([
      'https://cdn.example/i.png',
      '//cdn.example/x.css',
      'https://cdn.example/s.svg#i',
      'https://tracker.example/p',
    ]);
  });

  it('does not flag inert strings: SVG namespaces, demo URLs, relative assets', () => {
    const js = [
      'const svgNS="http://www.w3.org/2000/svg",xlinkNS="http://www.w3.org/1999/xlink";',
      'const demo={url:"https://github.example/HomeWarden/pull/4",relay:"http://192.168.1.50:8080"};',
      'const p=import("./fixture-abc.js");',
      'const t=`see https://vuejs.org/error-reference/#runtime-1`;',
    ].join('\n');
    expect(findExternalRefs('assets/index.js', js)).toEqual([]);
    const html = '<link rel="icon" href="./icon.svg"><link rel="manifest" href="./manifest.webmanifest"><script type="module" src="./assets/index.js"></script>';
    expect(findExternalRefs('index.html', html)).toEqual([]);
    expect(findExternalRefs('icon.svg', '<svg xmlns="http://www.w3.org/2000/svg"><circle r="2"/></svg>')).toEqual([]);
    expect(findExternalRefs('manifest.webmanifest', JSON.stringify({ start_url: './', scope: './', icons: [{ src: 'icon.svg' }] }))).toEqual([]);
  });
});
