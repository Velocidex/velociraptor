//go:build windows

/*
Velociraptor - Dig Deeper
Copyright (C) 2019-2025 Rapid7 Inc.

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published
by the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/
package securefile

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func openNoFollow(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_ATTRIBUTE_NORMAL,
		0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func trustedSIDs() ([]*windows.SID, error) {
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return nil, err
	}
	adminSID, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return nil, err
	}
	token := windows.GetCurrentProcessToken()
	tokenUser, err := token.GetTokenUser()
	if err != nil {
		return nil, err
	}

	sids := []*windows.SID{systemSID, adminSID}
	// NT SERVICE\TrustedInstaller owns Program Files. It is a trusted
	// system service so its write access does not make the location
	// attacker controllable.
	if ti, err := windows.StringToSid(
		"S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"); err == nil {
		sids = append(sids, ti)
	}

	seen := false
	for _, sid := range sids {
		if sid.Equals(tokenUser.User.Sid) {
			seen = true
			break
		}
	}
	if !seen {
		sids = append(sids, tokenUser.User.Sid)
	}
	return sids, nil
}

func isReparsePoint(path string) bool {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return true
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		return true
	}
	return attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// hasOnlyTrustedWriters checks the DACL of path and returns true only
// if every access-allowed ACE granting write-like access belongs to a
// trusted principal (SYSTEM, Administrators, TrustedInstaller or the
// current user).
func hasOnlyTrustedWriters(path string) bool {
	sd, err := windows.GetNamedSecurityInfo(
		path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || sd == nil {
		return false
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return false
	}

	trusted, err := trustedSIDs()
	if err != nil {
		return false
	}

	// Do not use FILE_GENERIC_WRITE here: it includes SYNCHRONIZE
	// and READ_CONTROL, which are present on ordinary read-only ACEs
	// and would make such ACEs look like write access.
	const writeMask = uint32(windows.GENERIC_ALL) |
		uint32(windows.GENERIC_WRITE) |
		uint32(windows.WRITE_DAC) |
		uint32(windows.WRITE_OWNER) |
		uint32(windows.DELETE) |
		uint32(windows.FILE_WRITE_DATA) |
		uint32(windows.FILE_APPEND_DATA) |
		uint32(windows.FILE_WRITE_ATTRIBUTES) |
		uint32(windows.FILE_WRITE_EA)

	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return false
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			// Inherit-only ACEs do not grant access to this object
			// itself. For example, the default C:\Users DACL includes
			// an inherit-only CREATOR OWNER full-control ACE which
			// applies to child objects, not to C:\Users.
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			// Be conservative: deny/object ACEs are not something we
			// create ourselves, so do not trust the directory.
			return false
		}
		if uint32(ace.Mask)&writeMask == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		ok := false
		for _, tsid := range trusted {
			if sid.Equals(tsid) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func verifyParentChain(path string) error {
	dir := filepath.Dir(path)
	for {
		vol := filepath.VolumeName(dir)
		root := vol + string(filepath.Separator)
		if dir == root || dir == "" || dir == "." {
			return nil
		}
		if isReparsePoint(dir) || !hasOnlyTrustedWriters(dir) {
			return fmt.Errorf("parent directory %v of %v is not secure", dir, path)
		}
		next := filepath.Dir(dir)
		if next == dir {
			return nil
		}
		dir = next
	}
}

func verifyOpenedFile(f *os.File, path string, fi os.FileInfo) error {
	if data, ok := fi.Sys().(*syscall.Win32FileAttributeData); ok {
		if data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return fmt.Errorf("%v is a reparse point", path)
		}
	}
	if isReparsePoint(path) {
		return fmt.Errorf("%v is a reparse point", path)
	}
	if !hasOnlyTrustedWriters(path) {
		return fmt.Errorf("%v is writable by an untrusted principal", path)
	}
	return nil
}

// IsSecureDir verifies that path is a real directory (not a reparse
// point) whose ACL only lets trusted principals write. Write access is
// checked separately with IsDirWritable.
func IsSecureDir(path string) bool {
	if isReparsePoint(path) {
		return false
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.IsDir() {
		return false
	}
	return hasOnlyTrustedWriters(path)
}

// IsBaseDirSafeForSubdir verifies that entries created inside path
// cannot be replaced by an untrusted principal.
func IsBaseDirSafeForSubdir(path string) bool {
	return IsSecureDir(path)
}

// EnsurePrivateDirPermissions replaces the DACL with a protected DACL
// granting full control (inheritable) only to SYSTEM, Administrators
// and the current user.
func EnsurePrivateDirPermissions(path string) error {
	trusted, err := trustedSIDs()
	if err != nil {
		return err
	}

	var pinner runtime.Pinner
	defer pinner.Unpin()

	entries := make([]windows.EXPLICIT_ACCESS, 0, len(trusted))
	for _, sid := range trusted {
		pinner.Pin(sid)
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.SET_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		})
	}

	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|
			windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil)
}

// SealDir is a no-op on Windows; the private DACL already prevents
// untrusted principals from modifying the sealed directory.
func SealDir(path string) error {
	return nil
}

func UnsealDir(path string) error {
	return nil
}
