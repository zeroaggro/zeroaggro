/** The cloud's rule for the names people give things: projects and analytics apps (store cleanName). */

/** Longest name after trimming, in characters (code points, as the server counts). */
export const MAX_NAME = 100;

export type NameFault = 'empty' | 'too_long' | 'control';

/** What the cloud would refuse about `name` of at most `max` characters, or null. Surrounding white space is trimmed first. */
export function nameFault(name: string, max = MAX_NAME): NameFault | null {
  const t = name.trim();
  if (t === '') return 'empty';
  if ([...t].length > max) return 'too_long';
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f-\u009f]/.test(t)) return 'control';
  return null;
}
