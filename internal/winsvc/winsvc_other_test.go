//go:build !windows

package winsvc

import (
	"errors"
	"testing"
)

func TestUnsupportedOutsideWindows(t *testing.T) {
	if code, ok := Run(Program{Name: "x"}); ok || code != 0 {
		t.Errorf("Run = %d, %v", code, ok)
	}
	m, ctx := Manager{Executable: "/x"}, t.Context()
	for op, err := range map[string]error{
		"install": m.Install(ctx, Config{Name: "x"}), "uninstall": m.Uninstall(ctx, "x"),
		"start": m.Start(ctx, "x"), "stop": m.Stop(ctx, "x"),
	} {
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: %v", op, err)
		}
	}
}
