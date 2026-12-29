/** The mockup's fixed "now": Fri 11 Dec 2026, 20:42 local time. */
export const FIXTURE_NOW = new Date(2026, 11, 11, 20, 42, 0, 0).getTime();

const MIN = 60_000;

/** ISO timestamp `dayOffset` days from the fixture day at local "HH:MM". */
export function at(dayOffset: number, hhmm: string): string {
  const [h, m] = hhmm.split(':').map(Number);
  const d = new Date(FIXTURE_NOW);
  d.setDate(d.getDate() + dayOffset);
  d.setHours(h ?? 0, m ?? 0, 0, 0);
  return d.toISOString();
}

/** ISO timestamp `seconds` before the fixture "now". */
export function ago(seconds: number): string {
  return new Date(FIXTURE_NOW - seconds * 1000).toISOString();
}

export function minutesAgo(minutes: number): string {
  return new Date(FIXTURE_NOW - minutes * MIN).toISOString();
}
