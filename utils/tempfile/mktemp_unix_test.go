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
	err := os.Chmod(base, 0700)
	assert.NoError(t, err)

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
	assert.Equal(t, int(stat.Mode().Perm()), 0700)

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
	err = os.WriteFile(file1, []byte("not a dir"), 0700)
	assert.NoError(t, err)

	// velo_tmp_2: a symlink pointing to a valid 0700 directory
	targetDir := t.TempDir()
	err = os.Chmod(targetDir, 0700)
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
	err := os.Chmod(realDir, 0700)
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
	if err := os.Chmod(fallback, 0700); err != nil {
		t.Fatalf("chmod fallback failed: %v", err)
	}
	t.Setenv("TMPDIR", fallback)

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, nonExistent)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != fallback {
		t.Errorf("expected fallback %q, got %q", fallback, got)
	}
}

func TestGetTempDirectory_RejectsUnwritableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to read-only directories; skipping")
	}

	base := t.TempDir()
	if err := os.Chmod(base, 0500); err != nil { // read + execute only
		t.Fatalf("chmod failed: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(base, 0700) // ensure t.TempDir() cleanup succeeds
	})

	fallback := t.TempDir()
	if err := os.Chmod(fallback, 0700); err != nil {
		t.Fatalf("chmod fallback failed: %v", err)
	}
	t.Setenv("TMPDIR", fallback)

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, base)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != fallback {
		t.Errorf("expected fallback %q because base is unwritable, got %q", fallback, got)
	}
}

func TestGetTempDirectory_RejectsWrongUID(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("must run as root to chown a test directory to another UID")
	}

	base := t.TempDir()
	if err := os.Chmod(base, 0755); err != nil {
		t.Fatalf("chmod failed: %v", err)
	}

	// Create velo_tmp_0 with 0700 owned by nobody (UID 65534 on most Linux distros)
	dir0 := filepath.Join(base, fmt.Sprintf(tempfile.VELO_TMP_PATTERN, 0))
	if err := os.Mkdir(dir0, 0700); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	if err := os.Chown(dir0, 65534, 65534); err != nil {
		t.Fatalf("chown failed: %v", err)
	}

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, base)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := filepath.Join(base, fmt.Sprintf(tempfile.VELO_TMP_PATTERN, 1))
	if got != expected {
		t.Errorf("expected %q (skipping wrong-UID dir), got %q", expected, got)
	}
}
