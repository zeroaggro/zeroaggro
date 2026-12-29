package selfupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/binswap"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func TestInContainer(t *testing.T) {
	cases := []struct {
		name  string
		files []string
		env   map[string]string
		want  bool
	}{
		{"host", nil, nil, false},
		{"image marker", nil, map[string]string{ContainerEnv: "1"}, true},
		{"any marker value", nil, map[string]string{ContainerEnv: "0"}, true},
		{"docker", []string{"/.dockerenv"}, nil, true},
		{"podman", []string{"/run/.containerenv"}, nil, true},
		{"nspawn", nil, map[string]string{"container": "systemd-nspawn"}, true},
		{"kubernetes", nil, map[string]string{"KUBERNETES_SERVICE_HOST": "10.0.0.1"}, true},
	}
	for _, tc := range cases {
		exists := func(p string) bool {
			for _, f := range tc.files {
				if f == p {
					return true
				}
			}
			return false
		}
		if got := inContainer(exists, func(k string) string { return tc.env[k] }); got != tc.want {
			t.Errorf("%s: inContainer = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSystemdSupervised(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"unit", map[string]string{"INVOCATION_ID": "abc", SupervisedEnv: "systemd"}, true},
		{"terminal under a user service", map[string]string{"INVOCATION_ID": "abc"}, false},
		{"marker without systemd", map[string]string{SupervisedEnv: "systemd"}, false},
		{"other marker", map[string]string{"INVOCATION_ID": "abc", SupervisedEnv: "yes"}, false},
	} {
		if got := systemdSupervised(func(k string) string { return tc.env[k] }); got != tc.want {
			t.Errorf("%s: systemdSupervised = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDefaultStateDir(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	if runtime.GOOS == "windows" {
		env["ProgramData"] = `D:\PD`
		if got := platformStateDir(get); got != `D:\PD\ZeroAggro\agent` {
			t.Errorf("state dir = %q", got)
		}
		return
	}
	if got := platformStateDir(get); got != "/var/lib/zeroaggro-agent" {
		t.Errorf("state dir = %q", got)
	}
	env["STATE_DIRECTORY"] = "/var/lib/za:/var/lib/other"
	if got := platformStateDir(get); got != "/var/lib/za" {
		t.Errorf("state dir with STATE_DIRECTORY = %q", got)
	}
}

func TestLivePathFromPrev(t *testing.T) {
	dir := t.TempDir()
	name := "zeroaggro-agent"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	live := filepath.Join(dir, name)
	got, err := binswap.LiveFromPrev(binswap.For(live).Prev)
	if err != nil || got != live {
		t.Fatalf("livePathFromPrev = %q, %v; want %q", got, err, live)
	}
	if _, err := binswap.LiveFromPrev(live); err == nil {
		t.Error("accepted the live binary as the guard")
	}
}

func TestRunSelfTest(t *testing.T) {
	dir := t.TempDir()
	if err := RunSelfTest(filepath.Join(dir, "missing")); err != nil {
		t.Errorf("missing state dir: %v", err)
	}
	if err := RunSelfTest(dir); err != nil {
		t.Errorf("empty state dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateName), []byte(`{"schema_version": 9}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var ce *corruptError
	if err := RunSelfTest(dir); !errors.As(err, &ce) {
		t.Errorf("unknown schema: %v, want a corrupt state error", err)
	}
	file := filepath.Join(dir, "file")
	os.WriteFile(file, nil, 0o600)
	if err := RunSelfTest(file); err == nil {
		t.Error("a file as the state dir passed")
	}
}

func TestSmokeTestTimesOut(t *testing.T) {
	hang := func(ctx context.Context, path string, args ...string) ([]byte, error) {
		if args[0] == "-version" {
			return []byte("zeroaggro-agent v1.1.0 (x)\n"), nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	defer func(d time.Duration) { smokeTimeout = d }(smokeTimeout)
	smokeTimeout = 200 * time.Millisecond
	start := time.Now()
	err := smokeTest(context.Background(), hang, update.ComponentAgent, "bin", "v1.1.0", "")
	if !errors.Is(err, errSmokeTimeout) || !strings.Contains(err.Error(), "did not finish") {
		t.Fatalf("err = %v, want errSmokeTimeout", err)
	}
	if d := time.Since(start); d < smokeTimeout || d > smokeTimeout+5*time.Second {
		t.Errorf("took %s, want about %s", d, smokeTimeout)
	}
}

func TestSmokeTestVersionPrefixIsExact(t *testing.T) {
	for out, ok := range map[string]bool{
		"zeroaggro-agent v1.1.0 (commit x)\n":    true,
		"zeroaggro-agent v1.1.0-rc.1 (commit x)": false,
		"zeroaggro-agent v1.1.00 (commit x)":     false,
		"zeroaggro-relay v1.1.0 (commit x)":      false,
		"":                                       false,
	} {
		run := func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if args[0] == "-version" {
				return []byte(out), nil
			}
			return nil, nil
		}
		if err := smokeTest(context.Background(), run, update.ComponentAgent, "bin", "v1.1.0", "cfg"); (err == nil) != ok {
			t.Errorf("%q: err = %v, want ok=%v", out, err, ok)
		}
	}
}
