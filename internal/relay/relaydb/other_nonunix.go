//go:build !unix && !windows

package relaydb

import "os"

func syncDir(string) error { return nil }

func copyOwner(string, os.FileInfo) error { return nil }
