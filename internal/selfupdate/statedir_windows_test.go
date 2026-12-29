//go:build windows

package selfupdate

import (
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/zeroaggro/zeroaggro/internal/updatestate"
)

// makeInsecureDir creates dir so that every local user could add files,
// as the inherited ACL of %ProgramData% does. The state directory checks
// themselves are tested in internal/updatestate.
func makeInsecureDir(t *testing.T, dir string) {
	t.Helper()
	user, err := updatestate.TokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sddl := "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;%U)(A;CI;0x116;;;BU)"
	sd, err := windows.SecurityDescriptorFromString(strings.ReplaceAll(sddl, "%U", user.String()))
	if err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err := windows.CreateDirectory(p, &sa); err != nil {
		t.Fatal(err)
	}
}
