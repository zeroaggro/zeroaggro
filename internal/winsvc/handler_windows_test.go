//go:build windows

package winsvc

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// execute runs h.Execute like the SCM does and returns its result and the
// statuses it reported. act runs once the service reports Running.
func execute(t *testing.T, h *handler, act func(req chan<- svc.ChangeRequest)) (bool, uint32, []svc.Status) {
	t.Helper()
	req := make(chan svc.ChangeRequest)
	status := make(chan svc.Status, 16)
	type result struct {
		specific bool
		code     uint32
	}
	done := make(chan result, 1)
	go func() {
		s, c := h.Execute([]string{"zeroaggro-test"}, req, status)
		done <- result{s, c}
	}()
	var states []svc.Status
	for {
		select {
		case st := <-status:
			states = append(states, st)
			if st.State == svc.Running && act != nil {
				go act(req)
				act = nil
			}
		case r := <-done:
			close(status)
			for st := range status {
				states = append(states, st)
			}
			return r.specific, r.code, states
		case <-time.After(10 * time.Second):
			t.Fatal("Execute did not return")
		}
	}
}

func blockingProgram(code int) func(ctx context.Context, name string) int {
	return func(ctx context.Context, _ string) int {
		<-ctx.Done()
		return code
	}
}

// Every kind of stop reports StopPending with the wait hint at once, and
// Execute returns (so the SCM sees Stopped) only once the program is done.
func TestServiceStopsCleanly(t *testing.T) {
	for _, cmd := range []svc.Cmd{svc.Stop, svc.Shutdown, svc.PreShutdown} {
		drained := false
		h := &handler{run: func(ctx context.Context, _ string) int {
			<-ctx.Done()
			time.Sleep(100 * time.Millisecond)
			drained = true
			return 0
		}}
		specific, code, got := execute(t, h, func(req chan<- svc.ChangeRequest) {
			req <- svc.ChangeRequest{Cmd: cmd}
			req <- svc.ChangeRequest{Cmd: cmd} // a repeated one changes nothing
		})
		if specific || code != 0 {
			t.Errorf("cmd %d: Execute = (%v, %d), want (false, 0)", cmd, specific, code)
		}
		if !drained {
			t.Errorf("cmd %d: Execute returned before the program", cmd)
		}
		wantStates(t, got, svc.StartPending, svc.Running, svc.StopPending)
		if p := got[2]; p.WaitHint != 30_000 || p.Accepts != 0 {
			t.Errorf("cmd %d: StopPending = %+v, want a wait hint of 30 s", cmd, p)
		}
	}
}

// PreShutdown is asked for only by a program whose service is installed
// with a preshutdown timeout.
func TestServiceAccepts(t *testing.T) {
	for preShutdown, want := range map[bool]svc.Accepted{
		false: svc.AcceptStop | svc.AcceptShutdown,
		true:  svc.AcceptStop | svc.AcceptShutdown | svc.AcceptPreShutdown,
	} {
		h := &handler{preShutdown: preShutdown, run: blockingProgram(0)}
		_, _, got := execute(t, h, func(req chan<- svc.ChangeRequest) { req <- svc.ChangeRequest{Cmd: svc.Stop} })
		wantStates(t, got, svc.StartPending, svc.Running, svc.StopPending)
		if got[1].Accepts != want {
			t.Errorf("preShutdown %v: accepts %b, want %b", preShutdown, got[1].Accepts, want)
		}
	}
}

func wantStates(t *testing.T, got []svc.Status, want ...svc.State) {
	t.Helper()
	states := make([]svc.State, len(got))
	for i, st := range got {
		states[i] = st.State
	}
	if !slices.Equal(states, want) {
		t.Fatalf("states = %v, want %v", states, want)
	}
}

// A restart request (the program returns 42 on its own) ends the service with
// service-specific exit code 42, so the SCM recovery actions restart it.
func TestServiceRestartRequestIsAFailureExit(t *testing.T) {
	h := &handler{run: func(context.Context, string) int { return 42 }}
	specific, code, _ := execute(t, h, nil)
	if !specific || code != 42 {
		t.Fatalf("Execute = (%v, %d), want (true, 42)", specific, code)
	}
}

// After a Stop the exit is clean even if the program asked for a restart in
// the meantime: an operator's stop must not start the recovery actions.
func TestServiceStopWinsOverRestart(t *testing.T) {
	h := &handler{run: blockingProgram(42)}
	specific, code, _ := execute(t, h, func(req chan<- svc.ChangeRequest) {
		req <- svc.ChangeRequest{Cmd: svc.Stop}
	})
	if specific || code != 0 {
		t.Fatalf("Execute = (%v, %d), want (false, 0)", specific, code)
	}
}

func TestServiceAnswersInterrogate(t *testing.T) {
	var name string
	h := &handler{run: func(ctx context.Context, n string) int {
		name = n
		<-ctx.Done()
		return 0
	}}
	_, _, states := execute(t, h, func(req chan<- svc.ChangeRequest) {
		req <- svc.ChangeRequest{Cmd: svc.Interrogate, CurrentStatus: svc.Status{State: svc.Running}}
		req <- svc.ChangeRequest{Cmd: svc.Stop}
	})
	wantStates(t, states, svc.StartPending, svc.Running, svc.Running, svc.StopPending)
	if name != "zeroaggro-test" {
		t.Errorf("service name = %q", name)
	}
}

// Only recovery actions that restart the service after every failure,
// including an exit with an error code, make it supervised.
func TestRestartsOnExit(t *testing.T) {
	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 5 * time.Second}
	none := mgr.RecoveryAction{Type: mgr.NoAction}
	reboot := mgr.RecoveryAction{Type: mgr.ComputerReboot}
	for _, tc := range []struct {
		name       string
		actions    []mgr.RecoveryAction
		onNonCrash bool
		want       bool
	}{
		{"restarts", []mgr.RecoveryAction{restart, restart, restart}, true, true},
		{"one restart repeats", []mgr.RecoveryAction{restart}, true, true},
		{"no actions", nil, true, false},
		{"crash only", []mgr.RecoveryAction{restart}, false, false},
		{"gives up after two", []mgr.RecoveryAction{restart, restart, none}, true, false},
		{"reboots", []mgr.RecoveryAction{restart, reboot}, true, false},
	} {
		if got := restartsOnExit(tc.actions, tc.onNonCrash); got != tc.want {
			t.Errorf("%s: restartsOnExit = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A console start (no service name) is never supervised, even if the
// process happens to run as a service.
func TestConsoleStartIsUnsupervised(t *testing.T) {
	if serviceName != "" {
		t.Fatalf("serviceName = %q in a test", serviceName)
	}
	var logs bytes.Buffer
	if Supervised(slog.New(slog.NewTextHandler(&logs, nil))) {
		t.Fatal("a console start is supervised")
	}
}

// recoveryActions reads a built-in service's recovery settings with
// query-only access (no administrator needed); an unknown service fails.
func TestRecoveryActionsQuery(t *testing.T) {
	if _, _, err := recoveryActions("EventLog"); err != nil {
		t.Fatalf("EventLog: %v", err)
	}
	if _, _, err := recoveryActions("zeroaggro-no-such-service"); err == nil {
		t.Fatal("an unknown service has recovery actions")
	}
}
