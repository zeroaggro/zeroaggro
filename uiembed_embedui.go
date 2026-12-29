//go:build embedui

// Package zeroaggro holds module-root assets: the embedded dashboard build.
// //go:embed cannot reach outside a package's directory, so the embed of
// ui/dist lives here at the module root.
//
// The relay (public/cmd/relay) and the cloud (cloud/cmd/cloud) serve it
// through pkg/webui. Build the dashboard first (`npm ci && npm run build` in
// public/ui), then `go build -tags embedui ./cmd/relay` in public/ or
// `go build -tags embedui ./cmd/cloud` in cloud/. Without ui/dist the
// embedui build fails at compile time.
package zeroaggro

import (
	"embed"
	"io/fs"
)

//go:embed all:ui/dist
var uiDist embed.FS

// UI returns the built dashboard (public/ui/dist, index.html at its root)
// and true.
func UI() (fs.FS, bool) {
	sub, err := fs.Sub(uiDist, "ui/dist")
	if err != nil {
		panic("zeroaggro: embedded ui/dist: " + err.Error())
	}
	return sub, true
}
