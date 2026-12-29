package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/relaydb"
)

// The database commands: "zeroaggro-relay backup" and "zeroaggro-relay db
// <op>" (docs/relay-operations.md, "Backup and restore" and "Docker"). They
// read only db_path from the config, never start the relay, and exit 0 on
// success, 1 when the operation failed and 2 on a usage or config error.
// The db operations print JSON on stdout for the host updater.
const dbUsage = `usage:
  zeroaggro-relay backup [-config FILE] -to FILE
  zeroaggro-relay backup [-config FILE] -dir DIR [-keep N]
  zeroaggro-relay db space [-config FILE]
  zeroaggro-relay db exists [-config FILE] [-recover] NAME...
  zeroaggro-relay db list [-config FILE]
  zeroaggro-relay db snapshot [-config FILE] pre_<v>
  zeroaggro-relay db swap [-config FILE] failed_<v>|unverified_<v> pre_<v>
  zeroaggro-relay db drop-snapshot [-config FILE] pre_<v>
  zeroaggro-relay db recover [-config FILE]
NAME is "live" or a kept file's name; the file is <db_path>.<NAME>.
`

// dbCommand runs args[0] ("backup" or "db") and returns the exit code; ok
// is false when args is not a database command.
func dbCommand(args []string, stdout, stderr io.Writer) (code int, ok bool) {
	if len(args) == 0 || (args[0] != "backup" && args[0] != "db") {
		return 0, false
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if args[0] == "backup" {
		return runBackup(ctx, args[1:], stdout, stderr), true
	}
	if len(args) < 2 {
		fmt.Fprint(stderr, dbUsage)
		return 2, true
	}
	return runDB(ctx, args[1], args[2:], stdout, stderr), true
}

// dbFlags parses the flags of a database command; db is nil on a usage
// or config error, which is printed.
func dbFlags(fs *flag.FlagSet, args []string, stderr io.Writer) (*relaydb.DB, []string) {
	configPath := fs.String("config", "relay.json", "path to the relay config (JSON); only db_path is read")
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, dbUsage) }
	if err := fs.Parse(args); err != nil {
		return nil, nil
	}
	path, err := config.LoadDBPath(*configPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return nil, nil
	}
	db, err := relaydb.New(path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return nil, nil
	}
	return &db, fs.Args()
}

func runBackup(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	to := fs.String("to", "", "write the backup to this file, which must not exist")
	dir := fs.String("dir", "", "write the backup to DIR/relay-<UTC time>.db")
	keep := fs.Int("keep", 0, "with -dir: keep only the N newest relay-<time>.db backups there (0 keeps all)")
	db, rest := dbFlags(fs, args, stderr)
	if db == nil {
		return 2
	}
	if len(rest) > 0 {
		fmt.Fprint(stderr, dbUsage)
		return 2
	}
	res, err := db.Backup(ctx, relaydb.BackupOptions{To: *to, Dir: *dir, Keep: *keep})
	if errors.Is(err, relaydb.ErrUsage) {
		fmt.Fprintln(stderr, err)
		fmt.Fprint(stderr, dbUsage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "backup failed:", err)
		if res.Path != "" {
			fmt.Fprintln(stdout, res.Summary())
		}
		return 1
	}
	fmt.Fprintln(stdout, res.Summary())
	return 0
}

func runDB(ctx context.Context, op string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("db "+op, flag.ContinueOnError)
	var recover *bool
	if op == "exists" {
		recover = fs.Bool("recover", false, "finish an interrupted swap first (only with the relay stopped)")
	}
	db, rest := dbFlags(fs, args, stderr)
	if db == nil {
		return 2
	}
	names := make([]relaydb.Name, 0, len(rest))
	for _, a := range rest {
		n, err := relaydb.ParseName(a)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		names = append(names, n)
	}
	want := map[string]int{"space": 0, "list": 0, "recover": 0, "snapshot": 1, "drop-snapshot": 1, "swap": 2}
	if n, fixed := want[op]; (fixed && len(names) != n) || (!fixed && op != "exists") || (op == "exists" && len(names) == 0) {
		fmt.Fprint(stderr, dbUsage)
		return 2
	}
	var out any
	var err error
	switch op {
	case "space":
		out, err = db.Space()
	case "exists":
		var ex map[relaydb.Name]bool
		ex, err = db.Exists(*recover, names...)
		out = ex
	case "list":
		var l []relaydb.Name
		l, err = db.List()
		if l == nil {
			l = []relaydb.Name{}
		}
		out = l
	case "snapshot":
		err = db.Snapshot(ctx, names[0])
		out = struct{}{}
	case "swap":
		err = db.Swap(ctx, names[0], names[1])
		out = struct{}{}
	case "drop-snapshot":
		err = db.Drop(names[0])
		out = struct{}{}
	case "recover":
		var done bool
		done, err = db.Recover()
		out = struct {
			Recovered bool `json:"recovered"`
		}{done}
	}
	if err != nil {
		fmt.Fprintf(stderr, "db %s failed: %v\n", op, err)
		switch {
		case errors.Is(err, relaydb.ErrUsage):
			return 2
		case errors.Is(err, relaydb.ErrSwapPending):
			return 3
		}
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
