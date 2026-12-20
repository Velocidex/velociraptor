//go:build windows

package tempfile_test

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
	"www.velocidex.com/golang/velociraptor/config"
	"www.velocidex.com/golang/velociraptor/utils/tempfile"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
)

func TestGetTempDirectory_BaseHas0700(t *testing.T) {
	raw_base := t.TempDir()
	base, err := filepath.EvalSymlinks(raw_base)
	assert.NoError(t, err)

	// On Windows, chmod does not actually work so we need to add DACLs
	err = tempfile.EnsureDirPermissions(base)
	assert.NoError(t, err)

	// Check the permissions are correct with cacls
	cmd := exec.Command("cacls", base, "/s")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, base)
	assert.NoError(t, err)
	assert.Equal(t, got, base)

	goldie.Assert(t, "BaseHas0700", []byte(strings.TrimSpace(strings.ReplaceAll(
		string(out), base, "<base>"))))
}

func TestGetTempDirectory_BaseTooPermissive_CreatesSubdir(t *testing.T) {
	raw_base := t.TempDir()
	base, err := filepath.EvalSymlinks(raw_base)
	assert.NoError(t, err)

	err = allowAllDirPermissions(base)
	assert.NoError(t, err)

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, base)
	assert.NoError(t, err)

	expected := filepath.Join(base, fmt.Sprintf(tempfile.VELO_TMP_PATTERN, 0))
	assert.Equal(t, got, expected)

	// Make sure the directory has good permissions
	cmd := exec.Command("cacls", base, "/s")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	goldie.Assert(t, "BaseTooPermissive_CreatesSubdir",
		[]byte(strings.TrimSpace(strings.ReplaceAll(string(out), base, "<base>"))))

	// Make sure we reuse the same directory as last time.
	got_again, err := tempfile.GetTempDirectory(config_obj, base)
	assert.NoError(t, err)
	assert.Equal(t, got_again, got)
}

func allowAllDirPermissions(path string) error {
	// Literally anyone can access
	trusted, err := windows.CreateWellKnownSid(windows.WinLocalAccountSid)
	if err != nil {
		return err
	}

	var pinner runtime.Pinner
	defer pinner.Unpin()

	entries := []windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.SET_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
			TrusteeValue: windows.TrusteeValueFromSID(trusted),
		},
	}}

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
