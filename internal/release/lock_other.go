//go:build !unix

package release

import "context"

// lockFile is a no-op off unix: the signer only runs on the Linux signing
// runner; other platforms build it for tests and operator subcommands.
func lockFile(context.Context, string) (func(), error) { return func() {}, nil }
