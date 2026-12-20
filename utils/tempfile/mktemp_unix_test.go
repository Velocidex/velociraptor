//go:build unix

package tempfile_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"www.velocidex.com/golang/velociraptor/config"
	"www.velocidex.com/golang/velociraptor/utils/tempfile"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

func TestGetTempDirectory_BaseHas0700(t *testing.T) {
	base := t.TempDir()
	err := os.Chmod(base, tempfile.DIR_PERMISSIONS)
	assert.NoError(t, err)

	// Permissions are very restrictive
	assert.Equal(t, tempfile.DIR_PERMISSIONS, 0700)

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, base)
	assert.NoError(t, err)
	assert.Equal(t, got, base)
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

	stat, err := os.Lstat(got)
	assert.NoError(t, err)
	assert.Equal(t, int(stat.Mode().Perm()), tempfile.DIR_PERMISSIONS)

	// Make sure we reuse the same directory as last time.
	got_again, err := tempfile.GetTempDirectory(config_obj, base)
	assert.NoError(t, err)
	assert.Equal(t, got_again, got)
}

func TestGetTempDirectory_SkipsBadSubdirs(t *testing.T) {
	base := t.TempDir()
	err := os.Chmod(base, 0755)
	assert.NoError(t, err)

	// velo_tmp_0: wrong permissions (0755)
	dir0 := filepath.Join(base, fmt.Sprintf(tempfile.VELO_TMP_PATTERN, 0))
	err = os.Mkdir(dir0, 0755)
	assert.NoError(t, err)

	// velo_tmp_1: a regular file instead of a directory
	file1 := filepath.Join(base, fmt.Sprintf(tempfile.VELO_TMP_PATTERN, 1))
	err = os.WriteFile(file1, []byte("not a dir"), tempfile.DIR_PERMISSIONS)
	assert.NoError(t, err)

	// velo_tmp_2: a symlink pointing to a valid 0700 directory
	targetDir := t.TempDir()
	err = os.Chmod(targetDir, tempfile.DIR_PERMISSIONS)
	assert.NoError(t, err)

	link2 := filepath.Join(base, fmt.Sprintf(tempfile.VELO_TMP_PATTERN, 2))
	err = os.Symlink(targetDir, link2)
	assert.NoError(t, err)

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, base)
	assert.NoError(t, err)

	expected := filepath.Join(base, fmt.Sprintf(tempfile.VELO_TMP_PATTERN, 3))
	assert.Equal(t, got, expected)
}

// If the base directory (the one that was specified by configuration)
// is a symlink, we resolve it at start time, and then continue to use
// the absolute path in future. This stops the symlink from changing
// at runtime from under us.
func TestGetTempDirectory_BaseIsSymlink(t *testing.T) {
	realDir := t.TempDir()
	err := os.Chmod(realDir, tempfile.DIR_PERMISSIONS)
	assert.NoError(t, err)

	link := filepath.Join(t.TempDir(), "base_symlink")
	err = os.Symlink(realDir, link)
	assert.NoError(t, err)

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, link)
	assert.NoError(t, err)
	assert.Equal(t, got, realDir)
}

func TestGetTempDirectory_FallbackWhenBaseInvalid(t *testing.T) {
	// Point to a non-existent path
	nonExistent := filepath.Join(t.TempDir(), "does_not_exist")

	// Redirect os.TempDir() so we don't pollute /tmp during tests
	fallback := t.TempDir()
	err := os.Chmod(fallback, tempfile.DIR_PERMISSIONS)
	assert.NoError(t, err)

	t.Setenv("TMPDIR", fallback)

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, nonExistent)
	assert.NoError(t, err)
	assert.Equal(t, got, fallback)
}

func TestGetTempDirectory_RejectsUnwritableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to read-only directories; skipping")
	}

	base := t.TempDir()
	err := os.Chmod(base, 0500)
	assert.NoError(t, err)
	t.Cleanup(func() {
		_ = os.Chmod(base, tempfile.DIR_PERMISSIONS) // ensure t.TempDir() cleanup succeeds
	})

	fallback := t.TempDir()
	err = os.Chmod(fallback, tempfile.DIR_PERMISSIONS)
	assert.NoError(t, err)
	t.Setenv("TMPDIR", fallback)

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, base)
	assert.NoError(t, err)
	assert.Equal(t, got, fallback)
}

func TestGetTempDirectory_RejectsWrongUID(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("must run as root to chown a test directory to another UID")
	}

	base := t.TempDir()
	err := os.Chmod(base, 0755)
	assert.NoError(t, err)

	// Create velo_tmp_0 with 0700 owned by nobody (UID 65534 on most Linux distros)
	dir0 := filepath.Join(base, fmt.Sprintf(tempfile.VELO_TMP_PATTERN, 0))
	err = os.Mkdir(dir0, tempfile.DIR_PERMISSIONS)
	assert.NoError(t, err)
	err = os.Chown(dir0, 65534, 65534)
	assert.NoError(t, err)

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, base)
	assert.NoError(t, err)

	expected := filepath.Join(base, fmt.Sprintf(tempfile.VELO_TMP_PATTERN, 1))
	assert.Equal(t, got, expected)
}
