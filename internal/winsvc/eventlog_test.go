package winsvc

import (
	"strings"
	"testing"
)

type fakeSink struct{ info, warn, err []string }

func (f *fakeSink) Info(_ uint32, m string) error    { f.info = append(f.info, m); return nil }
func (f *fakeSink) Warning(_ uint32, m string) error { f.warn = append(f.warn, m); return nil }
func (f *fakeSink) Error(_ uint32, m string) error   { f.err = append(f.err, m); return nil }
func (f *fakeSink) Close() error                     { return nil }

func TestEventLogWriterMapsLevels(t *testing.T) {
	sink := &fakeSink{}
	w := eventLogWriter{sink: sink}
	log := w.logger()
	log.Debug("d") // below the level
	log.Info("i", "k", "v")
	log.Warn("w")
	log.Error("e")
	for _, line := range []string{"level=DEBUG msg=d\n", "flag provided but not defined: -x\n", "\n"} {
		if _, err := w.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if len(sink.info) != 2 || len(sink.warn) != 1 || len(sink.err) != 2 {
		t.Fatalf("info %q, warn %q, error %q", sink.info, sink.warn, sink.err)
	}
	if sink.info[0] != `level=INFO msg=i k=v` {
		t.Errorf("info event = %q (no time, no newline expected)", sink.info[0])
	}
	if !strings.HasPrefix(sink.err[1], "flag provided") {
		t.Errorf("unlevelled line = %q", sink.err[1])
	}
	// Without an event log the writer drops everything.
	if n, err := (eventLogWriter{}).Write([]byte("x")); n != 1 || err != nil {
		t.Errorf("nil sink Write = %d, %v", n, err)
	}
}
