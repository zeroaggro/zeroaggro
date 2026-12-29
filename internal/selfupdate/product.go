package selfupdate

import "github.com/zeroaggro/zeroaggro/pkg/update"

// product is what differs between the programs that update themselves with
// this package. Everything else (feed, policy, swap, verification, guard,
// rollback, state) is the same for all of them.
type product struct {
	// title starts issue titles ("Relay binary directory ...").
	title string
	// unproven says in log lines that the program did not prove itself.
	unproven string
	// unhealthyCode is the status code of an install that waits because
	// the running version did not prove itself recently.
	unhealthyCode string
	// database: the program migrates a database at start, so a release is
	// installed only if the running version can use the database after a
	// rollback (Manager.rollbackUnsafe).
	database bool
	// announces: Issues also reports a release that is not installed by
	// itself. The agent leaves that to its receivers, which judge every
	// agent's version (ADR 0013); nobody judges the relay's.
	announces bool
}

// products are the programs that update themselves, by Options.Component.
var products = map[string]product{
	update.ComponentAgent: {
		title:         "Agent",
		unproven:      "no heartbeat was accepted",
		unhealthyCode: codeOffline,
	},
	update.ComponentRelay: {
		title:         "Relay",
		unproven:      "the readiness check did not keep passing",
		unhealthyCode: codeNotReady,
		database:      true,
		announces:     true,
	},
}
