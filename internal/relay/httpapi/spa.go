package httpapi

// The dashboard SPA is served by pkg/webui for every path outside /api
// (Options.UI); without a build it serves placeholderHTML.

// placeholderHTML is served when the relay is built without the SPA
// (without the embedui build tag).
const placeholderHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>ZeroAggro relay</title>
<style>
body{font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;padding:0 1rem;line-height:1.5;color:#1b1f24;background:#fff}
code{background:#eef0f3;padding:.1rem .3rem;border-radius:3px}
@media (prefers-color-scheme:dark){body{color:#e6e8eb;background:#14171a}code{background:#262a2f}}
</style>
</head>
<body>
<h1>ZeroAggro relay</h1>
<p>The relay is running. This build does not include the dashboard.</p>
<p>Build it with <code>npm ci &amp;&amp; npm run build</code> in <code>public/ui</code>, then build the relay with <code>go build -tags embedui ./cmd/relay</code>.</p>
<p>The read API is under <code>/api/v1/</code>; <code>/healthz</code> reports health.</p>
</body>
</html>
`
