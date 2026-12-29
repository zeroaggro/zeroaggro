package hostupdate

import "github.com/zeroaggro/zeroaggro/pkg/update"

// opsDocs is where the operator of one component reads about its updater:
// the runbook whose sections the report details and failure messages name,
// the logs, and how to start a run at once. The cloud's updater is the
// plain zeroaggro-updater unit (docs/ops.md); the relay's is the
// zeroaggro-updater@relay unit or the sidecar (docs/relay-operations.md).
type opsDocs struct {
	// runbook is the operations doc, from the repository root.
	runbook string
	// logs reads the updater's runs.
	logs string
	// runNow starts a run at once.
	runNow string
	// stateDir is the state directory of the shipped config.
	stateDir string
	// cutOff is the runbook section on a cut-off switch (switch_cut_off).
	cutOff string
	// space is the free space a snapshot needs (Space.required), in words.
	space string
}

// docsFor returns the docs of component (update.ComponentCloud or
// update.ComponentRelay; anything else gets the cloud's).
func docsFor(component string) opsDocs {
	if component == update.ComponentRelay {
		return opsDocs{
			runbook:  "docs/relay-operations.md",
			logs:     "journalctl -u zeroaggro-updater@relay (the sidecar: docker compose logs updater)",
			runNow:   "systemctl start zeroaggro-updater@relay (the sidecar: docker compose restart updater)",
			stateDir: "/var/lib/zeroaggro-updater-relay",
			cutOff:   codeSwitchCutOff,
			space:    "twice the database's size (the backup goes to the same volume first), a quarter of it more, and 1 GiB",
		}
	}
	return opsDocs{
		runbook:  "docs/ops.md",
		logs:     "journalctl -u zeroaggro-updater",
		runNow:   "systemctl start zeroaggro-updater",
		stateDir: DefaultStateDir,
		cutOff:   "Status and logs",
		space:    "the database's size, a quarter more, and 1 GiB",
	}
}

// section names a section of the runbook: `docs/ops.md, "swap_failed"`.
// Every name passed here is a heading in both docs
// (TestReportSectionsExist).
func (d opsDocs) section(name string) string { return d.runbook + `, "` + name + `"` }
