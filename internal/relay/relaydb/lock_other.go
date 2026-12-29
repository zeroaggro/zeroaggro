//go:build !(linux || darwin || freebsd)

package relaydb

// checkNotOpen is a no-op: Windows refuses to rename a file SQLite has
// open, and elsewhere no snapshot is ever taken (freeBytes fails), so
// there is nothing to swap.
func checkNotOpen(string) error { return nil }
