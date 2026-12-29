package release

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// The signer reads the protocol range from public/pkg/protocol's source at
// the signed commit; this keeps that package in a shape it can read and
// in step with the compiled constants.
func TestProtocolConstsOfThisRepo(t *testing.T) {
	dir := filepath.Join("..", "..", "pkg", "protocol")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		files[protocolDir+"/"+name] = b
	}
	got, err := protocolConsts(files)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != protocol.Version || got.MinSupported != protocol.MinSupportedVersion {
		t.Fatalf("signer reads %+v, the package compiles Version=%d MinSupportedVersion=%d", got, protocol.Version, protocol.MinSupportedVersion)
	}
}
