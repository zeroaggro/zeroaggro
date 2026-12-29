//go:build unix

package release

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestLockFileWaitsUntilContextEnds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "signer.lock")
	unlock, err := lockFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("run deadline")
	ctx, cancel := context.WithTimeoutCause(context.Background(), 1200*time.Millisecond, cause)
	defer cancel()
	start := time.Now()
	if _, err := lockFile(ctx, path); !errors.Is(err, cause) {
		t.Fatalf("got %v, want the context's cause while the lock is held", err)
	}
	if d := time.Since(start); d < time.Second {
		t.Fatalf("gave up after %s, before the context ended", d)
	}

	// Released while a run waits: that run gets the lock.
	go func() {
		time.Sleep(700 * time.Millisecond)
		unlock()
	}()
	unlock2, err := lockFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	unlock2()
}
