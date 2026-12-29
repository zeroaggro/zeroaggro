package winsvc

import (
	"log/slog"
	"strings"
)

// eventSink is the part of *eventlog.Log the writer uses.
type eventSink interface {
	Info(eid uint32, msg string) error
	Warning(eid uint32, msg string) error
	Error(eid uint32, msg string) error
	Close() error
}

// eventLogWriter writes each slog text record (one Write per record) as one
// event, with the record's level as the event type. Lines without a level
// (flag errors) are errors. Without a sink it drops everything.
type eventLogWriter struct{ sink eventSink }

const eventID = 1

func (w eventLogWriter) Write(p []byte) (int, error) {
	msg := strings.TrimRight(string(p), "\r\n")
	if w.sink == nil || msg == "" {
		return len(p), nil
	}
	var err error
	switch {
	case strings.HasPrefix(msg, "level=INFO"), strings.HasPrefix(msg, "level=DEBUG"):
		err = w.sink.Info(eventID, msg)
	case strings.HasPrefix(msg, "level=WARN"):
		err = w.sink.Warning(eventID, msg)
	default:
		err = w.sink.Error(eventID, msg)
	}
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w eventLogWriter) Close() error {
	if w.sink == nil {
		return nil
	}
	return w.sink.Close()
}

// logger logs to w as text without slog's time attribute: every event has
// its own time.
func (w eventLogWriter) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{ReplaceAttr: dropTime}))
}

func dropTime(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return a
}
