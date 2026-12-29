package updatestate

import (
	"slices"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// AddVersion returns list with v added once at the end, dropping the
// oldest (first) entries beyond max.
func AddVersion(list []string, v string, max int) []string {
	if slices.Contains(list, v) {
		return list
	}
	list = append(list, v)
	if n := len(list) - max; n > 0 {
		list = append([]string(nil), list[n:]...)
	}
	return list
}

// PruneVersions drops the versions at or below current (they can never be
// offered again) and those that do not parse. It reuses list's array. A
// current that does not parse leaves list unchanged.
func PruneVersions(list []string, current string) []string {
	cur, err := update.ParseVersion(current)
	if err != nil {
		return list
	}
	kept := list[:0]
	for _, f := range list {
		if v, err := update.ParseVersion(f); err == nil && v.Compare(cur) > 0 {
			kept = append(kept, f)
		}
	}
	return kept
}
