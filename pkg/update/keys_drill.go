//go:build zeroaggro_drill

// This file exists only in builds with the zeroaggro_drill tag, for the
// local update drills (deploy/agent/drill, scripts/windows-service-drill.ps1).
// No release workflow sets the tag, which drill_release_test.go checks; it
// also checks that a release-built agent does not contain drillMarker.
//
// The drill generates a throwaway signing key and CA when it runs and
// passes only their public parts at build time:
//
//	-ldflags "-X github.com/zeroaggro/zeroaggro/pkg/update.drillKey=<base64 Ed25519 public key>
//	          -X github.com/zeroaggro/zeroaggro/pkg/update.drillCA=<base64 of the CA PEM>"

package update

import (
	"crypto/x509"
	"encoding/base64"
)

// drillMarker names the drill key slot, so every drill binary contains it
// and a release binary never does.
const drillMarker = "zeroaggro-drill-build-not-for-release"

var (
	drillKey string // base64 Ed25519 public key; set with -ldflags -X
	drillCA  string // base64 of a PEM CA certificate; set with -ldflags -X
)

func init() {
	trustedKeySlots = append(trustedKeySlots, keySlot{drillMarker, drillKey})
	if drillCA == "" {
		return
	}
	pem, err := base64.StdEncoding.DecodeString(drillCA)
	if err != nil {
		panic("update: drill build: drillCA is not base64: " + err.Error())
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		panic("update: drill build: drillCA holds no PEM certificate")
	}
	drillRootCAs = pool
}
