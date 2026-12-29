package release

import (
	"context"
	"os/exec"
)

// NewTestToolchains is the real Rebuilder with buildUI in place of the
// dashboard build through sudo.
func NewTestToolchains(cfg RebuildConfig, stateDir string, buildUI func(ctx context.Context, uiDir string) error) Rebuilder {
	t := newToolchains(cfg, stateDir)
	t.buildUI = buildUI
	return t
}

// ExchangeUI is the signer's half of the dashboard build protocol.
func ExchangeUI(ctx context.Context, cmd *exec.Cmd, uiDir string) error {
	return exchangeUI(ctx, cmd, uiDir)
}

// KeepProcesses is b for a build that runs as the user running the tests,
// whose other processes must live.
func (b UIBuild) KeepProcesses() UIBuild {
	b.endProcesses = func() error { return nil }
	return b
}
