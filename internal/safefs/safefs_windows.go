package safefs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// NoFollow is the open flag that opens a symlink or other reparse point
// itself, not its target. Unlike O_NOFOLLOW it doesn't fail; a caller's
// regular-file check then refuses what it opened.
// TODO(windows-security): refuse reparse points at open, as O_NOFOLLOW does.
const NoFollow = windows.O_FILE_FLAG_OPEN_REPARSE_POINT

// The lock kinds Lock takes: shared, exclusive, and, ored in, don't wait.
const (
	LockSh = 0
	LockEx = windows.LOCKFILE_EXCLUSIVE_LOCK
	LockNB = windows.LOCKFILE_FAIL_IMMEDIATELY
)

// CheckOwner accepts path: Windows has no Unix owner or modes.
// TODO(windows-security): check the owner and the ACL instead.
func CheckOwner(path string, st fs.FileInfo, uid int, mask fs.FileMode) error {
	return nil
}

// OwnedBy reports true: Windows has no uid.
// TODO(windows-security): compare the file's owner to the user.
func OwnedBy(st fs.FileInfo, uid int) bool {
	return true
}

// Lock locks all of f with LockFileEx, shared or LockEx. With LockNB it
// fails at once, with syscall.EWOULDBLOCK, if f is locked. Closing f
// releases it.
func Lock(f *os.File, how int) error {
	err := windows.LockFileEx(windows.Handle(f.Fd()), uint32(how), 0, ^uint32(0), ^uint32(0), new(windows.Overlapped))
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return syscall.EWOULDBLOCK
	}
	return err
}

// CreatePrivate creates the new file path, failing if it exists, with an
// ACL that lets only the user open it, set as the file is created, so no
// other account can open it even for a moment, and inheriting nothing from
// its directory.
func CreatePrivate(path string) (*os.File, error) {
	me, err := user()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + me.String() + ")")
	if err != nil {
		return nil, fmt.Errorf("make a private ACL: %w", err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, sa,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

// CheckPrivate refuses f, the open file path, unless the user owns it (or
// the Administrators group or the system, as Windows makes an elevated
// process's files) and its ACL lets no other account in: an entry for
// anyone else but those two, who can read every file anyway, is refused,
// with the icacls command that makes it private. Account names are looked
// up only then.
func CheckPrivate(path string, f *os.File) error {
	me, err := user()
	if err != nil {
		return err
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the ACL of %s: %w", path, err)
	}
	trusted := func(s *windows.SID) bool {
		return s.Equals(me) || s.IsWellKnown(windows.WinLocalSystemSid) || s.IsWellKnown(windows.WinBuiltinAdministratorsSid)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("read the owner of %s: %w", path, err)
	}
	if !trusted(owner) {
		return fmt.Errorf("%s is not owned by you but by %s", path, account(owner))
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return fmt.Errorf("%s has no ACL, so everyone on this computer can open it: %s", path, fix(path, me, nil))
	}
	var others []*windows.SID
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return fmt.Errorf("read the ACL of %s: %w", path, err)
		}
		switch {
		case ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0:
			continue
		case ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE:
			return fmt.Errorf("%s has an ACL entry rapt can't check: %s; if rapt still refuses it, move it away and set up a new key", path, fix(path, me, nil))
		}
		if sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)); !trusted(sid) && !slices.ContainsFunc(others, sid.Equals) {
			others = append(others, sid)
		}
	}
	if len(others) > 0 {
		names := make([]string, len(others))
		for i, sid := range others {
			names[i] = account(sid)
		}
		return fmt.Errorf("%s can be opened by %s too: %s", path, strings.Join(names, ", "), fix(path, me, others))
	}
	return nil
}

// fix is the advice for a file path that is not private to me: the icacls
// command that drops its inherited entries, leaves me full control and
// removes the explicit entries of the accounts in others.
func fix(path string, me *windows.SID, others []*windows.SID) string {
	cmd := `icacls "` + path + `" /inheritance:r /grant:r "` + account(me) + `:F"`
	if len(others) > 0 {
		cmd += " /remove"
		for _, sid := range others {
			cmd += ` "` + account(sid) + `"`
		}
	}
	return "it must be private to you; run: " + cmd
}

// user is the SID of the account rapt runs as.
func user() (*windows.SID, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("find your Windows account: %w", err)
	}
	return u.User.Sid, nil
}

// account is the name of the account or group sid is, DOMAIN\name, or,
// if it has none, the SID as icacls takes one: *S-1-….
func account(sid *windows.SID) string {
	name, domain, _, err := sid.LookupAccount("")
	switch {
	case err != nil:
		return "*" + sid.String()
	case domain == "":
		return name
	}
	return domain + `\` + name
}

// Links is how many names (hard links) the open file f has.
func Links(f *os.File) (uint64, error) {
	var d windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &d); err != nil {
		return 0, fmt.Errorf("stat %s: %w", f.Name(), err)
	}
	return uint64(d.NumberOfLinks), nil
}
