package updatestate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/zeroaggro/zeroaggro/internal/atomicfile"
)

// ErrTooLarge is returned (wrapped) by ReadFile for a file over its limit.
var ErrTooLarge = errors.New("file is too large")

// CorruptError reports a state file that exists but cannot be used. The
// updaters never reset such a file on their own: the operator removes it.
type CorruptError struct {
	Path string
	Err  error
}

func (e *CorruptError) Error() string { return fmt.Sprintf("%s is corrupt: %v", e.Path, e.Err) }
func (e *CorruptError) Unwrap() error { return e.Err }

// ReadFile reads the file at path, at most max bytes; ok is false when it
// does not exist. A larger file yields an error matching ErrTooLarge.
func ReadFile(path string, max int64) (data []byte, ok bool, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(io.LimitReader(f, max+1)); err != nil {
		return nil, false, err
	}
	if int64(buf.Len()) > max {
		return nil, true, fmt.Errorf("%w: larger than %d bytes", ErrTooLarge, max)
	}
	return buf.Bytes(), true, nil
}

// ReadJSON decodes the state file at path (at most max bytes) into v; ok
// is false when it does not exist. The file must hold exactly one JSON
// object; unknown fields are allowed (a newer version may add some before
// rolling back to this one), so a schema version field is the caller's
// compatibility gate. A file over the limit or that does not decode is a
// *CorruptError.
func ReadJSON(path string, max int64, v any) (ok bool, err error) {
	raw, ok, err := ReadFile(path, max)
	if errors.Is(err, ErrTooLarge) {
		return true, &CorruptError{Path: path, Err: err}
	}
	if err != nil || !ok {
		return false, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(v); err != nil {
		return true, &CorruptError{Path: path, Err: err}
	}
	if dec.More() {
		return true, &CorruptError{Path: path, Err: errors.New("trailing data")}
	}
	return true, nil
}

// WriteJSON replaces path atomically with v as indented JSON and a final
// newline, mode 0600.
func WriteJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(raw, '\n'), 0o600)
}

// Remove deletes path if it exists and syncs its directory.
func Remove(path string) error {
	err := os.Remove(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	atomicfile.SyncDir(filepath.Dir(path))
	return nil
}
