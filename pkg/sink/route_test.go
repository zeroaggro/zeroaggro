package sink_test

import (
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

func routeIssue(sev protocol.Severity, tags ...string) protocol.Issue {
	return protocol.Issue{Severity: sev, RouteTags: tags}
}

func TestRouteAdmitsAndReceives(t *testing.T) {
	cases := []struct {
		name          string
		route         sink.Route
		issue         protocol.Issue
		admits, recvs bool
	}{
		{"empty tags admit untagged", sink.Route{}, routeIssue(protocol.SeverityInfo), true, true},
		{"empty tags admit tagged", sink.Route{Tags: []string{}}, routeIssue(protocol.SeverityInfo, "ops"), true, true},
		{"tagged route skips untagged", sink.Route{Tags: []string{"ops"}}, routeIssue(protocol.SeverityCritical), false, false},
		{"any common tag", sink.Route{Tags: []string{"dev", "ops"}}, routeIssue(protocol.SeverityWarn, "home", "ops"), true, true},
		{"disjoint", sink.Route{Tags: []string{"dev"}}, routeIssue(protocol.SeverityCritical, "ops"), false, false},
		{"below threshold admitted, not received", sink.Route{MinSeverity: protocol.SeverityCritical}, routeIssue(protocol.SeverityWarn), true, false},
		{"at threshold", sink.Route{MinSeverity: protocol.SeverityWarn}, routeIssue(protocol.SeverityWarn), true, true},
		{"above threshold", sink.Route{MinSeverity: protocol.SeverityWarn}, routeIssue(protocol.SeverityCritical), true, true},
		{"zero threshold receives info", sink.Route{}, routeIssue(protocol.SeverityInfo), true, true},
	}
	for _, c := range cases {
		if got := c.route.Admits(c.issue); got != c.admits {
			t.Errorf("%s: Admits = %v, want %v", c.name, got, c.admits)
		}
		if got := c.route.Receives(c.issue); got != c.recvs {
			t.Errorf("%s: Receives = %v, want %v", c.name, got, c.recvs)
		}
	}
}

func TestRouteKeepsIsSticky(t *testing.T) {
	crit := sink.Route{Tags: []string{"ops"}, MinSeverity: protocol.SeverityCritical}
	cases := []struct {
		name  string
		issue protocol.Issue
		holds bool
		want  bool
	}{
		{"held below threshold stays", routeIssue(protocol.SeverityWarn, "ops"), true, true},
		{"not held below threshold stays out", routeIssue(protocol.SeverityWarn, "ops"), false, false},
		{"not held escalates in", routeIssue(protocol.SeverityCritical, "ops"), false, true},
		{"held, tags no longer match", routeIssue(protocol.SeverityCritical, "dev"), true, false},
	}
	for _, c := range cases {
		if got := crit.Keeps(c.issue, c.holds); got != c.want {
			t.Errorf("%s: Keeps = %v, want %v", c.name, got, c.want)
		}
	}
}
