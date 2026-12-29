// Package cloudbeat sends the relay's own heartbeat to ZeroAggro Cloud
// (issue #150, ADR 0017), so that a dead relay, host or internet connection
// raises an issue somewhere that is still running. The relay reports like an
// agent, over the agent's ingest client: POST {cloud}/api/v1/heartbeat with
// the token of its entry in the cloud project. It is the relay's only
// channel to the cloud, and it only connects outwards.
//
// A heartbeat carries the relay's version, host, self-update status and the
// collector counts of protocol.CollectorHealth. Nothing else leaves the
// relay: no agent data, no issues, and no collector ID, name, host, account
// or error text.
//
// It means "this relay works", not only "this process runs": while Ready
// fails (the database does not answer, its disk is full or read-only) no
// heartbeat is sent, and the cloud reports the relay as unreachable.
package cloudbeat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/ingest"
	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

const (
	product        = "zeroaggro-relay"
	requestTimeout = 10 * time.Second
	readyTimeout   = 5 * time.Second
)

// Options configures a Sender. Cloud, Version, Ready and Logger are
// required.
type Options struct {
	Cloud config.Cloud
	// Version is the relay's build version.
	Version string
	// Ready reports whether the relay can do its work (store.Store.Ready and
	// ProbeWrite).
	Ready func(ctx context.Context) error
	// Update returns the self-update status; nil when the relay has no
	// self-updater (in a container).
	Update func() protocol.UpdateStatus
	// Collectors returns the collector counts; nil means none.
	Collectors func() []protocol.CollectorHealth
	Logger     *slog.Logger

	// Transport is a test seam (default: the ingest HTTP transport).
	Transport ingest.Transport
}

// probeFile is the file ProbeWrite writes and removes.
const probeFile = ".zeroaggro-write-probe"

// ProbeWrite reports whether dir takes a small file, as the relay's
// database there needs: a full or read-only disk still answers reads.
func ProbeWrite(dir string) error {
	path := filepath.Join(dir, probeFile)
	err := os.WriteFile(path, make([]byte, 16<<10), 0o600)
	if rerr := os.Remove(path); err == nil && rerr != nil {
		err = rerr
	}
	return err
}

// Sender sends the heartbeats. Create it with New.
type Sender struct {
	opt      Options
	client   *ingest.Client
	hostname string
	// failing: the last beat was not delivered. Used only by Run's loop.
	failing bool
}

// New returns a Sender, or an error if the hostname is unknown.
func New(o Options) (*Sender, error) {
	host := o.Cloud.Hostname
	if host == "" {
		var err error
		if host, err = os.Hostname(); err != nil || host == "" {
			return nil, errors.New("cloud heartbeat: the OS hostname is unavailable; set cloud.hostname")
		}
	}
	if o.Transport == nil {
		o.Transport = ingest.NewProductTransport(product, o.Version, requestTimeout)
	}
	client, err := ingest.NewClient(ingest.Options{
		Primary:   ingest.Endpoint{URL: o.Cloud.URL, Token: o.Cloud.Token.Reveal()},
		Transport: o.Transport,
		Logger:    o.Logger.With("to", "cloud"),
	})
	if err != nil {
		return nil, fmt.Errorf("cloud heartbeat: %w", err)
	}
	return &Sender{opt: o, client: client, hostname: host}, nil
}

// Run sends one heartbeat at once and then one per interval, until ctx is
// done. A failed heartbeat is retried within its interval and then dropped;
// the next one repairs everything, because heartbeats carry no history.
func (s *Sender) Run(ctx context.Context) {
	t := time.NewTicker(s.opt.Cloud.Interval)
	defer t.Stop()
	for {
		s.beat(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// beat sends one heartbeat and logs when the state changes.
func (s *Sender) beat(ctx context.Context) {
	err := s.send(ctx)
	switch {
	case ctx.Err() != nil:
	case err != nil && !s.failing:
		s.failing = true
		s.opt.Logger.Warn("the cloud does not get this relay's heartbeat and will report it as unreachable", "err", err)
	case err == nil && s.failing:
		s.failing = false
		s.opt.Logger.Info("the cloud gets this relay's heartbeat again")
	}
}

func (s *Sender) send(ctx context.Context) error {
	// At most one interval, so a slow cloud never piles heartbeats up.
	ctx, cancel := context.WithTimeout(ctx, s.opt.Cloud.Interval)
	defer cancel()
	rctx, stop := context.WithTimeout(ctx, readyTimeout)
	err := s.opt.Ready(rctx)
	stop()
	if err != nil {
		return fmt.Errorf("the relay is not ready: %w", err)
	}
	return s.client.SendHeartbeat(ctx, s.heartbeat())
}

func (s *Sender) heartbeat() protocol.Heartbeat {
	hb := protocol.Heartbeat{
		AgentVersion: s.opt.Version, Hostname: s.hostname, OS: runtime.GOOS, Arch: runtime.GOARCH,
		IntervalSec: int(s.opt.Cloud.Interval / time.Second),
	}
	if s.opt.Update != nil {
		u := s.opt.Update()
		hb.Update = &u
	}
	if s.opt.Collectors != nil {
		hb.Collectors = s.opt.Collectors()
	}
	return hb
}
