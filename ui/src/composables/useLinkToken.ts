import { useRoute, useRouter } from 'vue-router';
import { takeLinkSecret, type LinkSecret } from '../router/linkSecrets';

/** A `?token=` value as it came in: a non-empty string, else null (missing, empty or repeated). */
export function nonEmptyToken(raw: unknown): string | null {
  return typeof raw === 'string' && raw ? raw : null;
}

/**
 * The secret of the mailed link this view's route was opened with, or null when it carried none.
 * The router took it out of the address bar and the history entry before the view mounted
 * (router/linkSecrets.ts); the caller holds it in memory from now on, and it is handed out once.
 */
export function useLinkSecret(): LinkSecret | null {
  const route = useRoute();
  return typeof route.name === 'string' ? takeLinkSecret(useRouter(), route.name) : null;
}

/**
 * The token of a mailed link (`<PUBLIC_URL>/#/<route>?token=…`, sent by the cloud's tokenLink),
 * for a view routed at that link: useLinkSecret checked by `parse` (default: any non-empty
 * string), so null when the link carried none or a value `parse` refuses.
 */
export function useLinkToken(parse: (raw: unknown) => string | null = nonEmptyToken): string | null {
  const secret = useLinkSecret();
  return secret ? parse(secret.raw) : null;
}
