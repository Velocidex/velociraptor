//go:build windows

package tempfile_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"www.velocidex.com/golang/velociraptor/config"
	"www.velocidex.com/golang/velociraptor/utils/tempfile"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
)

func TestGetTempDirectory_BaseHas0700(t *testing.T) {
	base := t.TempDir()

	// On Windows, chmod does not actually work so we need to add DACLs
	err := tempfile.EnsureDirPermissions(base)
	assert.NoError(t, err)

	// Check the permissions are correct with cacls
	cmd := exec.Command("cacls", base, "/s")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, base)
	assert.NoError(t, err)
	assert.Equal(t, got, base)

	goldie.Assert(t, "BaseHas0700", []byte(strings.ReplaceAll(
		string(out), base, "<base>")))
}

func TestGetTempDirectory_BaseTooPermissive_CreatesSubdir(t *testing.T) {
	base := t.TempDir()
	err := os.Chmod(base, 0755)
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

	goldie.Assert(t, "BaseTooPermissive_CreatesSubdir", []byte(strings.ReplaceAll(
		string(out), base, "<base>")))

	// Make sure we reuse the same directory as last time.
	got_again, err := tempfile.GetTempDirectory(config_obj, base)
	assert.NoError(t, err)
	assert.Equal(t, got_again, got)
}
