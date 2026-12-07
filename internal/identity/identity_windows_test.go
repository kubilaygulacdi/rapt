package identity

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestKeyACL: on Windows key.pem is created with an ACL for the user
// alone, inheriting nothing, and a key.pem whose ACL lets anyone else in
// is refused.
func TestKeyACL(t *testing.T) {
	dir := newDir(t)
	mustCreate(t, dir)
	path := filepath.Join(dir, keyFile)

	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if dacl.AceCount != 1 || windows.GetAce(dacl, 0, &ace) != nil || !(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(u.User.Sid) {
		t.Errorf("key.pem's ACL is %s, want one entry, for the user", sd)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Errorf("key.pem's ACL is %s, want it protected from inheritance", sd)
	}
	if _, err := Load(dir); err != nil {
		t.Fatalf("Load() = %v", err)
	}

	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	open, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_READ,
		AccessMode:        windows.GRANT_ACCESS,
		Trustee:           windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP, TrusteeValue: windows.TrusteeValueFromSID(everyone)},
	}}, dacl)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, open, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "can be opened by") || !strings.Contains(err.Error(), "/inheritance:r") || !strings.Contains(err.Error(), "/remove \"") {
		t.Errorf("Load() of a key everyone can read = %v, want a refusal with the fix, which removes the entry", err)
	}
	// The fix as the error gives it, the accounts by SID.
	if out, err := exec.Command("icacls", path, "/inheritance:r", "/grant:r", "*"+u.User.Sid.String()+":F", "/remove", "*"+everyone.String()).CombinedOutput(); err != nil {
		t.Fatalf("icacls: %v\n%s", err, out)
	}
	if _, err := Load(dir); err != nil {
		t.Errorf("Load() after the fix = %v", err)
	}
}
