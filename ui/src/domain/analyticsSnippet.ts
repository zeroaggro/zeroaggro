/**
 * The integration snippets of the Apps & Keys drawer: the official C# (`public/sdk/csharp`) and C
 * (`public/sdk/c`) SDKs and a curl call against the ingest contract (`docs/analytics-api.md`,
 * schema v1). Each snippet is a list of parts, so the view can highlight comments and literals
 * without HTML strings, and the copied text is exactly what is shown.
 */

/** The public ingest endpoint: write-only, authenticated by an app's public key. */
export const INGEST_URL = 'https://in.zeroaggro.com/api/v1/analytics/ingest';

/** Shown instead of a key that can't be read any more (the cloud keeps only its hash). */
export const KEY_PLACEHOLDER = 'za_pub_…';

export type SnippetLang = 'csharp' | 'c' | 'curl';

export const SNIPPET_LANGS: readonly { id: SnippetLang; label: string }[] = [
  { id: 'csharp', label: 'C#' },
  { id: 'c', label: 'C' },
  { id: 'curl', label: 'curl' },
];

/** `k`: a comment; `v`: a literal or a called member; plain text otherwise. */
export interface SnippetPart {
  text: string;
  tone?: 'k' | 'v';
}

const k = (text: string): SnippetPart => ({ text, tone: 'k' });
const v = (text: string): SnippetPart => ({ text, tone: 'v' });
const t = (text: string): SnippetPart => ({ text });

/** A C# or C string literal of `s` (keys never need escapes, but stay safe). */
const stringLiteral = (s: string) =>
  `"${s.replace(/\\/g, '\\\\').replace(/"/g, '\\"').replace(/\r/g, '\\r').replace(/\n/g, '\\n')}"`;

export function csharpSnippet(key: string | null): SnippetPart[] {
  return [
    t('using ZeroAggro.Analytics;\n\n'),
    k('// Opt-in by default: nothing is sent until the player accepts.'),
    t('\n_analytics = new '),
    v('AnalyticsClient'),
    t('(new '),
    v('AnalyticsOptions'),
    t('('),
    v(stringLiteral(key ?? KEY_PLACEHOLDER)),
    t(', '),
    v('"0.4.2"'),
    t('));\nif (_analytics.Consent == AnalyticsConsent.Undecided)\n    ShowConsentPrompt(); '),
    k('// then _analytics.SetConsent(AnalyticsConsent.Accepted);'),
    t('\n\n'),
    k('// Sessions and heartbeats are automatic. Levels use the standard convention:'),
    t('\n_analytics.'),
    v('LevelStart'),
    t('('),
    v('"1-1"'),
    t(', attempt: 1);\n_analytics.'),
    v('LevelEnd'),
    t('('),
    v('"1-1"'),
    t(', LevelOutcome.Pass);\n\n'),
    k('// Custom events use flat key-value props:'),
    t('\nvar props = new AnalyticsProps()\n    .'),
    v('Add'),
    t('('),
    v('"item"'),
    t(', '),
    v('"sword"'),
    t(')\n    .'),
    v('Add'),
    t('('),
    v('"count"'),
    t(', 1);\n_analytics.'),
    v('Track'),
    t('('),
    v('"shop.buy"'),
    t(', props);\n\n'),
    k('// On shutdown: sends session.end and flushes queued events.'),
    t('\n_analytics.'),
    v('Dispose'),
    t('();'),
  ];
}

export function cSnippet(key: string | null): SnippetPart[] {
  return [
    t('#include '),
    v('"zeroaggro_analytics.h"'),
    t('\n\n'),
    k('// Opt-in by default: nothing is sent until the player accepts.'),
    t('\nza_options opts = '),
    v('za_options_default'),
    t('('),
    v(stringLiteral(key ?? KEY_PLACEHOLDER)),
    t(', '),
    v('"0.4.2"'),
    t(');\nza_client *analytics = '),
    v('za_client_create'),
    t('(&opts);\nif (za_client_get_consent(analytics) == ZA_CONSENT_UNDECIDED)\n    show_consent_prompt(); '),
    k('// then za_client_set_consent(analytics, ZA_CONSENT_ACCEPTED);'),
    t('\n\n'),
    k('// Sessions and heartbeats are automatic. Levels use the standard convention:'),
    t('\n'),
    v('za_client_level_start'),
    t('(analytics, '),
    v('"1-1"'),
    t(', 1, NULL, 0);\n'),
    v('za_client_level_end'),
    t('(analytics, '),
    v('"1-1"'),
    t(', ZA_OUTCOME_PASS, -1, 0, NULL, 0);\n\n'),
    k('// Custom events use flat key-value props:'),
    t('\nza_prop props[] = {\n    '),
    v('za_prop_str'),
    t('('),
    v('"item"'),
    t(', '),
    v('"sword"'),
    t('),\n    '),
    v('za_prop_num'),
    t('('),
    v('"count"'),
    t(', 1),\n};\n'),
    v('za_client_track'),
    t('(analytics, '),
    v('"shop.buy"'),
    t(', props, 2);\n\n'),
    k('// On shutdown: sends session.end and flushes queued events.'),
    t('\n'),
    v('za_client_destroy'),
    t('(analytics);'),
  ];
}

export function curlSnippet(key: string | null): SnippetPart[] {
  return [
    t('curl -i -X POST '),
    v(INGEST_URL),
    t(' \\\n  -H '),
    v(`"Authorization: Bearer ${key ?? KEY_PLACEHOLDER}"`),
    t(' \\\n  -H '),
    v('"Content-Type: application/json"'),
    t(
      " \\\n  -d '{\n" +
        '    "v": 1,\n' +
        '    "session_id": "550e8400-e29b-41d4-a716-446655440000",\n' +
        '    "game_version": "0.4.2",\n' +
        '    "os_family": "windows",\n' +
        '    "events": [\n' +
        '      { "seq": 1, "name": "session.start", "elapsed_ms": 0 },\n' +
        '      { "seq": 2, "name": "level.start", "elapsed_ms": 4200,\n' +
        '        "props": { "level": "1-1", "attempt": 1 } }\n' +
        '    ]\n' +
        "  }'\n",
    ),
    k('# HTTP/2 204 No Content'),
  ];
}

export function snippet(lang: SnippetLang, key: string | null): SnippetPart[] {
  switch (lang) {
    case 'csharp':
      return csharpSnippet(key);
    case 'c':
      return cSnippet(key);
    case 'curl':
      return curlSnippet(key);
  }
}

/** What Copy puts on the clipboard: the snippet exactly as shown. */
export function snippetText(parts: readonly SnippetPart[]): string {
  return parts.map((p) => p.text).join('');
}
