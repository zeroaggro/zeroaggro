//go:build !embedui

// Package zeroaggro holds module-root assets: the embedded dashboard build.
// //go:embed cannot reach outside a package's directory, so the embed of
// ui/dist lives here at the module root.
package zeroaggro

import "io/fs"

// UI returns the built dashboard (public/ui/dist, index.html at its root)
// and true when the binary was built with the embedui tag. This build has
// none: it returns nil, false and the relay and the cloud serve their
// placeholder pages.
func UI() (fs.FS, bool) { return nil, false }
