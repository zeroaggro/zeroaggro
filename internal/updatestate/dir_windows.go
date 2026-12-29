//go:build windows

package updatestate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileDeleteChild is FILE_DELETE_CHILD (not in x/sys/windows).
const fileDeleteChild = 0x40

// writeRights are the access rights that let a principal change the state
// directory or what is in it.
const writeRights = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
	windows.FILE_WRITE_ATTRIBUTES | fileDeleteChild | windows.DELETE | windows.WRITE_DAC |
	windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL

// MkDir creates missing parents normally and the state directory
// itself with a protected DACL: full control for SYSTEM, Administrators and
// the process's own account, nothing inherited. (Under %ProgramData% the
// inherited ACL would let every local user add files.) An existing
// directory is left as it is and checked by CheckDir.
func MkDir(dir string) error {
	if _, err := os.Lstat(dir); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	user, err := TokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(
		"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user.String() + ")")
	if err != nil {
		return fmt.Errorf("state dir security descriptor: %w", err)
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err := windows.CreateDirectory(p, &sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return &os.PathError{Op: "mkdir", Path: dir, Err: err}
	}
	return nil
}

// CheckDir refuses a state directory another user could write: its
// owner must be SYSTEM, Administrators or the process's account, and no
// other principal may hold a right to change it or its files (an
// inherit-only ACE counts: it applies to the files). Otherwise anyone who
// can write it could plant pending.json (forcing a rollback), hold the
// lock or plant a state.json that stops updates.
func CheckDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is not a directory", dir)
	}
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("reading the security of %s: %w", dir, err)
	}
	return CheckSecurity(dir, sd)
}

// CheckSecurity applies CheckDir's owner and DACL rules to sd.
func CheckSecurity(dir string, sd *windows.SECURITY_DESCRIPTOR) error {
	trusted, err := trustedSIDs()
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return &InsecureDirError{Dir: dir, Why: "it has no owner"}
	}
	if !sidIn(owner, trusted) {
		return &InsecureDirError{Dir: dir, Why: "it is owned by " + sidName(owner)}
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return &InsecureDirError{Dir: dir, Why: "it has no access list (everyone may write it)"}
	}
	creatorOwner, err := windows.CreateWellKnownSid(windows.WinCreatorOwnerSid)
	if err != nil {
		return err
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return fmt.Errorf("reading the access list of %s: %w", dir, err)
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
		default:
			return &InsecureDirError{Dir: dir, Why: fmt.Sprintf("its access list has an entry of type %d", ace.Header.AceType)}
		}
		if uint32(ace.Mask)&writeRights == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		// CREATOR OWNER stands for whoever creates a file, and only
		// trusted principals can create one here.
		if sidIn(sid, trusted) || sid.Equals(creatorOwner) {
			continue
		}
		return &InsecureDirError{Dir: dir, Why: sidName(sid) + " may write it"}
	}
	return nil
}

func TokenUser() (*windows.SID, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("reading the process's account: %w", err)
	}
	return tu.User.Sid.Copy()
}

// trustedSIDs are the principals that may own and write the state
// directory: SYSTEM, Administrators and the process's own account.
func trustedSIDs() ([]*windows.SID, error) {
	user, err := TokenUser()
	if err != nil {
		return nil, err
	}
	out := []*windows.SID{user}
	for _, t := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinBuiltinAdministratorsSid} {
		s, err := windows.CreateWellKnownSid(t)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func sidIn(s *windows.SID, set []*windows.SID) bool {
	for _, t := range set {
		if s.Equals(t) {
			return true
		}
	}
	return false
}

// sidName is "DOMAIN\name (S-1-...)" or just the SID string.
func sidName(s *windows.SID) string {
	if acct, dom, _, err := s.LookupAccount(""); err == nil {
		if dom != "" {
			acct = dom + `\` + acct
		}
		return acct + " (" + s.String() + ")"
	}
	return s.String()
}

// CheckFile refuses a file another user could change: a regular file (not
// a symlink) whose owner and DACL pass CheckSecurity's rules. Errors are
// *InsecurePathError, or the Lstat error.
func CheckFile(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return &InsecurePathError{Path: path, Why: "it is not a regular file"}
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("reading the security of %s: %w", path, err)
	}
	var ide *InsecureDirError
	if err := CheckSecurity(path, sd); errors.As(err, &ide) {
		return &InsecurePathError{Path: path, Why: ide.Why}
	} else if err != nil {
		return err
	}
	return nil
}

// CheckAncestors does nothing on Windows: the host updater, the only
// caller that needs it, runs on Linux only, and the agent's state
// directory check does not use it.
func CheckAncestors(string) error { return nil }
