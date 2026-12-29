package hostupdate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// pgRunner answers the Postgres rollback point's commands: the Compose
// version check, and "exec -T postgres ..." through answer, which gets the
// argv after the service name.
type pgRunner struct {
	t       *testing.T
	prefix  []string // the compose argv up to and including the service
	version string
	answer  func(args []string) (string, error)
	calls   [][]string
}

func (r *pgRunner) Run(_ context.Context, argv, _ []string) ([]byte, error) {
	if strings.Join(argv, " ") == r.version {
		return []byte("2.29.1\n"), nil
	}
	if len(argv) < len(r.prefix) || !slices.Equal(argv[:len(r.prefix)], r.prefix) {
		r.t.Fatalf("unexpected command %q", argv)
	}
	args := argv[len(r.prefix):]
	r.calls = append(r.calls, args)
	out, err := r.answer(args)
	return []byte(out), err
}

// psqlArgs is the psql argv before its -c arguments; the last one is the
// database or conninfo (appOf).
var psqlArgs = []string{"psql", "-X", "-q", "-A", "-t", "-w", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "postgres"}

// appOf returns the application_name a psql argv sets: "" for plain -d
// postgres, ok false for another command.
func appOf(args []string) (app string, ok bool) {
	n := len(psqlArgs)
	if len(args) < n || !slices.Equal(args[:n-1], psqlArgs[:n-1]) {
		return "", false
	}
	if args[n-1] == "postgres" {
		return "", true
	}
	app, found := strings.CutPrefix(args[n-1], "dbname=postgres application_name=")
	return app, found && app != ""
}

// sqlOf returns the -c arguments of a psql argv; nil for another command.
func sqlOf(args []string) []string {
	if _, ok := appOf(args); !ok {
		return nil
	}
	var sqls []string
	rest := args[len(psqlArgs):]
	for i := 0; i+1 < len(rest); i += 2 {
		if rest[i] != "-c" {
			return nil
		}
		sqls = append(sqls, rest[i+1])
	}
	return sqls
}

func newPostgresFixture(t *testing.T, answer func(args []string) (string, error)) (*Postgres, *pgRunner) {
	t.Helper()
	f := newDockerFixture(t)
	r := &pgRunner{t: t, version: f.version, answer: answer,
		prefix: append(strings.Fields(f.compose), "exec", "-T", "postgres")}
	f.d.run = r
	p := NewPostgres(f.d, Database{Service: "postgres", Name: "zeroaggro", User: "postgres"})
	p.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return p, r
}

const dfOut = "Filesystem     1024-blocks    Used Available Capacity Mounted on\n/dev/sda1         81000000 1000000  52428800       2% /var/lib/postgresql/data\n"

func TestPostgresSpace(t *testing.T) {
	for _, tc := range []struct {
		name, row, df string
		want          Space
		err           string
	}{
		{"ok", "f|1234567|/var/lib/postgresql/data|t|-1|0|f|t", dfOut, Space{Database: 1234567, Free: 52428800 * 1024}, ""},
		{"replica", "t|1234567|/var/lib/postgresql/data|t|-1|0|f|t", dfOut, Space{}, "read-only replica"},
		{"grants", "f|1234567|/var/lib/postgresql/data|f|-1|0|f|t", dfOut, Space{}, "GRANTs"},
		{"connection limit", "f|1234567|/var/lib/postgresql/data|t|5|0|f|t", dfOut, Space{}, "connection limit"},
		{"settings", "f|1234567|/var/lib/postgresql/data|t|-1|2|f|t", dfOut, Space{}, "ALTER DATABASE"},
		{"template", "f|1234567|/var/lib/postgresql/data|t|-1|0|t|t", dfOut, Space{}, "template"},
		{"missing", "", dfOut, Space{}, "does not exist"},
		{"odd dir", "f|1234567|/var/lib/$(reboot)|t|-1|0|f|t", dfOut, Space{}, "data directory"},
		{"odd size", "f|-1|/var/lib/postgresql/data|t|-1|0|f|t", dfOut, Space{}, "size"},
		{"odd df", "f|1234567|/var/lib/postgresql/data|t|-1|0|f|t", "df: no such file\n", Space{}, "df output"},
		{"odd available", "f|1234567|/var/lib/postgresql/data|t|-1|0|f|t", strings.Replace(dfOut, "52428800", "-5", 1), Space{}, "available"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, r := newPostgresFixture(t, func(args []string) (string, error) {
				if sql := sqlOf(args); len(sql) == 1 && strings.Contains(sql[0], "pg_is_in_recovery()") {
					if !strings.Contains(sql[0], "d.datname = 'zeroaggro'") {
						t.Errorf("space query %q", sql[0])
					}
					return tc.row + "\n", nil
				}
				if slices.Equal(args, []string{"df", "-P", "-k", "/var/lib/postgresql/data"}) {
					return tc.df, nil
				}
				return "", fmt.Errorf("unexpected %q", args)
			})
			got, err := p.Space(context.Background())
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("error %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("Space %+v %v, want %+v (calls %q)", got, err, tc.want, r.calls)
			}
		})
	}
}

func TestPostgresExists(t *testing.T) {
	p, _ := newPostgresFixture(t, func(args []string) (string, error) {
		sql := sqlOf(args)
		if len(sql) != 1 || sql[0] != "SELECT datname FROM pg_database WHERE datname IN ('zeroaggro_pre_v1_2_0', 'zeroaggro_failed_v1_2_0') ORDER BY 1" {
			return "", fmt.Errorf("unexpected %q", args)
		}
		return "zeroaggro_pre_v1_2_0\n", nil
	})
	got, err := p.Exists(context.Background(), snap120, fail120)
	if err != nil || !got[snap120] || got[fail120] || len(got) != 2 {
		t.Fatalf("Exists %v %v", got, err)
	}
	if _, err := p.Exists(context.Background(), "x'; DROP DATABASE zeroaggro; --"); err == nil {
		t.Fatal("an invalid name reached SQL")
	}
}

func TestPostgresDerived(t *testing.T) {
	p, _ := newPostgresFixture(t, func(args []string) (string, error) {
		sql := sqlOf(args)
		if len(sql) != 1 || sql[0] != "SELECT datname FROM pg_database WHERE starts_with(datname, 'zeroaggro_pre_') OR starts_with(datname, 'zeroaggro_failed_') OR starts_with(datname, 'zeroaggro_unverified_') ORDER BY 1" {
			return "", fmt.Errorf("unexpected %q", args)
		}
		return "zeroaggro_failed_v1_2_0\nzeroaggro_pre_v1_4_0\nzeroaggro_unverified_v1_2_0\n", nil
	})
	got, err := p.Derived(context.Background())
	if err != nil || !slices.Equal(got, []DBName{fail120, snap140, UnverifiedName(liveDB, "v1.2.0")}) {
		t.Fatalf("Derived %v %v", got, err)
	}
	p, _ = newPostgresFixture(t, func([]string) (string, error) { return "Zeroaggro_pre_x\n", nil })
	if _, err := p.Derived(context.Background()); err == nil {
		t.Fatal("an odd name was accepted")
	}
}

func TestPostgresSnapshot(t *testing.T) {
	var created, app string
	p, _ := newPostgresFixture(t, func(args []string) (string, error) {
		sql := sqlOf(args)
		switch {
		case len(sql) == 1 && strings.HasPrefix(sql[0], "SELECT pg_get_userbyid(datdba)"):
			return "za_owner\n", nil
		case len(sql) == 1 && strings.HasPrefix(sql[0], "CREATE DATABASE"):
			created = sql[0]
			app, _ = appOf(args)
			return "", nil
		}
		return "", fmt.Errorf("unexpected %q", args)
	})
	if err := p.Snapshot(context.Background(), snap120); err != nil {
		t.Fatal(err)
	}
	if want := `CREATE DATABASE "zeroaggro_pre_v1_2_0" WITH TEMPLATE "zeroaggro" OWNER "za_owner" STRATEGY FILE_COPY`; created != want || app != snapshotApp {
		t.Fatalf("snapshot SQL %q as %q, want %q as %q", created, app, want, snapshotApp)
	}
	for _, n := range []DBName{liveDB, fail120, "other_pre_v1_2_0"} {
		if err := p.Snapshot(context.Background(), n); err == nil {
			t.Errorf("Snapshot(%s) accepted", n)
		}
	}
}

func TestPostgresSwap(t *testing.T) {
	const busy = `psql: ERROR:  database "zeroaggro" is being accessed by other users`
	for _, tc := range []struct {
		name    string
		fails   []error // the rename's result per attempt
		renames int
		err     bool
	}{
		{"first try", []error{nil}, 1, false},
		{"a session reconnects once", []error{errors.New(busy), nil}, 2, false},
		{"sessions keep coming", []error{errors.New(busy), errors.New(busy), errors.New(busy)}, swapAttempts, true},
		{"other error", []error{errors.New("psql: connection refused")}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			renames := 0
			p, _ := newPostgresFixture(t, func(args []string) (string, error) {
				sql := sqlOf(args)
				if len(sql) != 2 || !strings.HasPrefix(sql[0], "SELECT count(pg_terminate_backend(pid, 5000)) FROM pg_stat_activity WHERE datname IN ('zeroaggro', 'zeroaggro_pre_v1_2_0')") {
					return "", fmt.Errorf("unexpected %q", args)
				}
				// Both renames in one -c: one transaction.
				if want := `ALTER DATABASE "zeroaggro" RENAME TO "zeroaggro_failed_v1_2_0"; ALTER DATABASE "zeroaggro_pre_v1_2_0" RENAME TO "zeroaggro"`; sql[1] != want {
					return "", fmt.Errorf("renames %q, want %q", sql[1], want)
				}
				renames++
				return "", tc.fails[renames-1]
			})
			err := p.Swap(context.Background(), fail120, snap120)
			if (err != nil) != tc.err || renames != tc.renames {
				t.Fatalf("Swap: %v after %d attempts, want error %v after %d", err, renames, tc.err, tc.renames)
			}
		})
	}
	p, r := newPostgresFixture(t, func([]string) (string, error) { return "", nil })
	// The kept name must be a failed or unverified name of the live one:
	// never a snapshot's, another database's or the live name.
	for _, args := range [][2]DBName{{fail120, liveDB}, {fail120, fail120}, {snap120, snap120}, {fail120, "other_pre_v1"},
		{snap140, snap120}, {"other_failed_v1_2_0", snap120}, {"zeroaggro_x", snap120}} {
		if err := p.Swap(context.Background(), args[0], args[1]); err == nil {
			t.Errorf("Swap(%s, %s) accepted", args[0], args[1])
		}
	}
	if len(r.calls) != 0 {
		t.Fatalf("refused swaps ran %q", r.calls)
	}
}

func TestPostgresDrop(t *testing.T) {
	p, r := newPostgresFixture(t, func(args []string) (string, error) {
		if sql := sqlOf(args); len(sql) == 1 && sql[0] == `DROP DATABASE IF EXISTS "zeroaggro_pre_v1_2_0"` {
			return "", nil
		}
		return "", fmt.Errorf("unexpected %q", args)
	})
	if err := p.Drop(context.Background(), snap120); err != nil {
		t.Fatal(err)
	}
	for _, n := range []DBName{liveDB, fail120, "postgres", "other_pre_v1_2_0", "zeroaggro_pre_"} {
		if err := p.Drop(context.Background(), n); err == nil {
			t.Errorf("Drop(%s) accepted", n)
		}
	}
	if len(r.calls) != 1 {
		t.Fatalf("calls %q", r.calls)
	}
}

func TestNewRollbackPoint(t *testing.T) {
	f := newDockerFixture(t)
	if rp := NewRollbackPoint(f.cfg, f.d); rp != nil {
		t.Fatalf("a rollback point without a database section: %v", rp)
	}
	f.cfg.Database = &Database{Service: "postgres", Name: "zeroaggro", User: "postgres"}
	if _, ok := NewRollbackPoint(f.cfg, f.d).(*Postgres); !ok {
		t.Fatal("no Postgres rollback point")
	}
}

// A copy that failed or ran out of time is ended in the server before
// Snapshot returns: cancel, wait, terminate, wait.
func TestPostgresSnapshotStopsTheCopy(t *testing.T) {
	const sel = " FROM pg_stat_activity WHERE application_name = 'zeroaggro-updater-snapshot' AND pid <> pg_backend_pid()"
	for _, tc := range []struct {
		name string
		// left is how many session counts answer 1 before they answer 0;
		// -1: never 0.
		left       int
		terminated bool
		err        string
	}{
		{"gone at once", 0, false, ""},
		{"gone after the cancel", 3, false, ""},
		{"needs the terminate", 40, true, ""},
		{"never ends", -1, true, "the copy may still run in the server"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cancels, terminates, counts int
			p, r := newPostgresFixture(t, func(args []string) (string, error) {
				sql := sqlOf(args)
				switch {
				case len(sql) != 1:
				case strings.HasPrefix(sql[0], "SELECT pg_get_userbyid(datdba)"):
					return "za_owner\n", nil
				case strings.HasPrefix(sql[0], "CREATE DATABASE"):
					return "", context.DeadlineExceeded
				case sql[0] == "SELECT count(pg_cancel_backend(pid))"+sel:
					if app, _ := appOf(args); app != "" {
						t.Errorf("the cancel runs as %q, the copy's own application_name", app)
					}
					cancels++
					return "1\n", nil
				case sql[0] == "SELECT count(pg_terminate_backend(pid))"+sel:
					terminates++
					return "1\n", nil
				case sql[0] == "SELECT count(*)"+sel:
					counts++
					if tc.left < 0 || counts <= tc.left {
						return "1\n", nil
					}
					return "0\n", nil
				}
				return "", fmt.Errorf("unexpected %q", args)
			})
			err := p.Snapshot(context.Background(), snap120)
			if err == nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Snapshot: %v, want the copy's error", err)
			}
			if tc.err == "" && strings.Contains(err.Error(), "may still run") || tc.err != "" && !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("Snapshot: %v, want %q", err, tc.err)
			}
			if cancels != 1 || (terminates == 1) != tc.terminated || terminates > 1 {
				t.Fatalf("%d cancels, %d terminates (calls %q)", cancels, terminates, r.calls)
			}
		})
	}
}
