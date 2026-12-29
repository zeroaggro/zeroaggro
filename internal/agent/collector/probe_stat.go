package collector

import (
	"context"
	"os"
)

// IsDir ignores ctx: stat cannot be cancelled (the disk collector's read
// guard bounds how long a round waits for it).
func (p *systemProbe) IsDir(_ context.Context, path string) (bool, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	return fi.IsDir(), nil
}
