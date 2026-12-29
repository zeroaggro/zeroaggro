//go:build windows

package updatestate

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// mkDirSDDL creates dir with the DACL in sddl ("%U" is the current user).
func mkDirSDDL(t *testing.T, dir, sddl string) {
	t.Helper()
	user, err := TokenUser()
	if err != nil {
		t.Fatal(err)
	}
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

// TestCheckSecurityOwner: the owner must be trusted (an untrusted owner
// can rewrite the DACL). Real directories owned by someone else need
// privileges to create, so this checks in-memory descriptors.
func TestCheckSecurityOwner(t *testing.T) {
	user, err := TokenUser()
	if err != nil {
		t.Fatal(err)
	}
	dacl := "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + user.String() + ")"
	for owner, ok := range map[string]bool{"SY": true, "BA": true, user.String(): true, "BU": false, "WD": false, "AU": false} {
		sd, err := windows.SecurityDescriptorFromString("O:" + owner + dacl)
		if err != nil {
			t.Fatal(err)
		}
		err = CheckSecurity("dir", sd)
		var ide *InsecureDirError
		if ok && err != nil || !ok && !errors.As(err, &ide) {
			t.Errorf("owner %s: err = %v, want ok=%v", owner, err, ok)
		}
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)")
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckSecurity("dir", sd); err == nil {
		t.Error("a descriptor without an owner passed")
	}
}

func TestCheckDirWindows(t *testing.T) {
	base := t.TempDir()
	private := filepath.Join(base, "private")
	if err := MkDir(private); err != nil {
		t.Fatal(err)
	}
	if err := CheckDir(private); err != nil {
		t.Fatalf("a new state dir: %v", err)
	}
	sd, err := windows.GetNamedSecurityInfo(private, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if ctl, _, err := sd.Control(); err != nil || ctl&windows.SE_DACL_PROTECTED == 0 {
		t.Errorf("the new state dir's DACL is not protected (control %#x, %v)", ctl, err)
	}
	for name, sddl := range map[string]string{
		"users add files":       "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;%U)(A;CI;0x116;;;BU)",
		"users modify files":    "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;%U)(A;OICIIO;0x1301bf;;;BU)",
		"everyone full control": "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;%U)(A;OICI;FA;;;WD)",
		"authenticated users":   "D:P(A;OICI;FA;;;%U)(A;OICI;GW;;;AU)",
	} {
		dir := filepath.Join(base, strings.ReplaceAll(name, " ", "_"))
		mkDirSDDL(t, dir, sddl)
		var ide *InsecureDirError
		if err := CheckDir(dir); !errors.As(err, &ide) {
			t.Errorf("%s: err = %v, want InsecureDirError", name, err)
		}
	}
	for name, sddl := range map[string]string{
		"users read only": "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;%U)(A;OICI;0x1200a9;;;BU)",
		"creator owner":   "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;%U)(A;OICIIO;FA;;;CO)",
		"guests denied":   "D:P(D;OICI;FA;;;BG)(A;OICI;FA;;;SY)(A;OICI;FA;;;%U)",
	} {
		dir := filepath.Join(base, strings.ReplaceAll(name, " ", "_"))
		mkDirSDDL(t, dir, sddl)
		if err := CheckDir(dir); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
