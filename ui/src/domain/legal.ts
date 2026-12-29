/**
 * The legal pages of ZeroAggro Cloud (§ 5 DDG Impressum, privacy policy, terms; `site/`). They
 * belong to the operator of app.zeroaggro.com, so only the cloud shows them: a self-hosted
 * relay and the demo never link there. Plain navigation links, opened in a new tab; the SPA
 * loads nothing from zeroaggro.com.
 */
export interface LegalLink {
  readonly id: 'impressum' | 'privacy' | 'terms';
  readonly label: string;
  readonly href: string;
}

export const LEGAL = {
  impressum: { id: 'impressum', label: 'Legal Notice (Impressum)', href: 'https://zeroaggro.com/imprint' },
  privacy: { id: 'privacy', label: 'Privacy', href: 'https://zeroaggro.com/privacy' },
  terms: { id: 'terms', label: 'Terms', href: 'https://zeroaggro.com/terms' },
} as const satisfies Record<string, LegalLink>;

/** Footer order. */
export const LEGAL_LINKS: readonly LegalLink[] = [LEGAL.impressum, LEGAL.privacy, LEGAL.terms];

/** `rel` for every legal link: a new tab that gets no `window.opener` and no referrer. */
export const LEGAL_REL = 'noopener noreferrer';

/**
 * Shown while the Terms box of a sign-up is unticked on submit: the Terms must be accepted
 * explicitly (§ 305 Abs. 2 BGB), so an unticked box blocks the request and says why.
 */
export const TERMS_REQUIRED = 'Accept the Terms of Service to create an account.';
