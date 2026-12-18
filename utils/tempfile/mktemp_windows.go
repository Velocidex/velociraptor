//go:build windows

package tempfile

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// Standard Windows inheritance flags corresponding to (OI)(CI)
	oiCiFlags = windows.NO_INHERITANCE
)

func ensureDirPermissions(path string) error {
	if !isRunningAsSystem() {
		return nil
	}

	adminSID, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return err
	}
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}

	// DACL does not inherit from parent.
	const inheritance = windows.NO_INHERITANCE

	entries := []windows.EXPLICIT_ACCESS{
		{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       inheritance,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_GROUP,
				TrusteeValue: windows.TrusteeValueFromSID(adminSID),
			},
		},
		{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       inheritance,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_USER,
				TrusteeValue: windows.TrusteeValueFromSID(systemSID),
			},
		},
	}

	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return err
	}

	// Apply the DACL and disable inheritance from the parent directory.
	err = windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		acl,
		nil,
	)
	return err
}

func isDirSecureAndWritable(path string) bool {
	if !isRunningAsSystem() {
		return isDirWritable(path)
	}

	if !hasValidSystemACL(path) {
		return false
	}

	return isDirWritable(path)
}

func isRunningAsSystem() bool {
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return false
	}

	var token windows.Token
	err = windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token)
	if err != nil {
		return false
	}
	defer token.Close()

	tokenUser, err := token.GetTokenUser()
	if err != nil {
		return false
	}

	return windows.EqualSid(tokenUser.User.Sid, systemSID)
}

func hasValidSystemACL(path string) bool {
	sd, err := windows.GetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		return false
	}

	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return false
	}

	adminSID, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return false
	}
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return false
	}

	// Below we check for the exact DACL we set above. This has to be
	// an identical match because we disable inheritance.
	var hasAdminAllow, hasSystemAllow bool

	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return false
		}

		aceFlags := ace.Header.AceFlags
		aceSID := (*windows.SID)(unsafe.Pointer(&ace.SidStart))

		// DACL does not inherit from parent.
		inheritance := (aceFlags & windows.NO_INHERITANCE) == windows.NO_INHERITANCE

		switch ace.Header.AceType {
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			// Check for Full Control: either GENERIC_ALL or FILE_ALL_ACCESS
			isFull := (ace.Mask&windows.STANDARD_RIGHTS_ALL) == windows.STANDARD_RIGHTS_ALL ||
				(ace.Mask&windows.GENERIC_ALL) == windows.GENERIC_ALL

			if windows.EqualSid(aceSID, adminSID) && inheritance && isFull {
				hasAdminAllow = true

			} else if windows.EqualSid(aceSID, systemSID) && inheritance && isFull {
				hasSystemAllow = true

			} else {
				// Any other allow ACE weakens the directory permissions
				return false
			}

		default:
			return false
		}
	}

	return hasAdminAllow && hasSystemAllow
}
