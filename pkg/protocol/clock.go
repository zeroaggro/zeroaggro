package protocol

import "time"

// MaxClockSkew is how far ahead of a receiver's clock an agent timestamp may
// lie and still count as current. Agent clocks drift; a few minutes are
// tolerated, more means the agent's clock is wrong (ADR 0001, clock skew
// amendment).
const MaxClockSkew = 5 * time.Minute

// PruneClockMargin is added to MaxClockSkew when retention deletes stored
// future-dated samples. Ingest accepts a sample up to its own now +
// MaxClockSkew, and an ingest transaction may still be in flight (or run on
// another instance whose clock is slightly ahead) while retention reads its
// clock, so the retention cutoff is deliberately looser than FutureDated.
const PruneClockMargin = time.Minute

// PruneFutureBound is the time after which retention deletes a stored
// sample as future-dated: now + MaxClockSkew + PruneClockMargin. Callers
// read now fresh for every delete batch, never once per run, or a long run
// would delete samples ingest accepted after it started.
func PruneFutureBound(now time.Time) time.Time {
	return now.Add(MaxClockSkew + PruneClockMargin)
}

// FutureDated reports whether t lies more than MaxClockSkew after now, the
// receiver's clock. Exactly now + MaxClockSkew is still current. This is the
// one rule every receiver applies to metric sample times.
func FutureDated(t, now time.Time) bool {
	return t.After(now.Add(MaxClockSkew))
}

// DropFutureMetrics returns the samples of ms that are not FutureDated at
// now, in order, and how many it dropped. Future-dated samples are not a
// validation error: a receiver drops them and accepts the rest of the batch,
// so the snapshots that travel with them (which may carry the agent's own
// clock-skew issue) still apply. ms is never modified; when nothing is
// dropped, ms itself is returned.
func DropFutureMetrics(ms []MetricSample, now time.Time) (kept []MetricSample, dropped int) {
	for i, m := range ms {
		if !FutureDated(m.Time, now) {
			continue
		}
		kept = make([]MetricSample, i, len(ms)-1)
		copy(kept, ms[:i])
		for _, m := range ms[i:] {
			if FutureDated(m.Time, now) {
				dropped++
				continue
			}
			kept = append(kept, m)
		}
		return kept, dropped
	}
	return ms, 0
}
