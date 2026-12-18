//go:build unix

package tempfile_test

import (
	"os"
	"path/filepath"
	"testing"

	"www.velocidex.com/golang/velociraptor/config"
	"www.velocidex.com/golang/velociraptor/utils/tempfile"
)

func TestGetTempDirectory_BaseHas0700(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatalf("chmod failed: %v", err)
	}

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, base)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != base {
		t.Errorf("expected base dir %q, got %q", base, got)
	}
}

func TestGetTempDirectory_BaseTooPermissive_CreatesSubdir(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0755); err != nil {
		t.Fatalf("chmod failed: %v", err)
	}

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, base)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := filepath.Join(base, "Velociraptor0")
	if got != expected {
		t.Errorf("expected %q, got %q", expected, got)
	}

	stat, err := os.Lstat(got)
	if err != nil {
		t.Fatalf("lstat failed: %v", err)
	}
	if stat.Mode().Perm() != 0700 {
		t.Errorf("expected mode 0700, got %o", stat.Mode().Perm())
	}
}

func TestGetTempDirectory_SkipsBadSubdirs(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0755); err != nil {
		t.Fatalf("chmod failed: %v", err)
	}

	// Velociraptor0: wrong permissions (0755)
	dir0 := filepath.Join(base, "Velociraptor0")
	if err := os.Mkdir(dir0, 0755); err != nil {
		t.Fatalf("mkdir dir0 failed: %v", err)
	}

	// Velociraptor1: a regular file instead of a directory
	file1 := filepath.Join(base, "Velociraptor1")
	if err := os.WriteFile(file1, []byte("not a dir"), 0700); err != nil {
		t.Fatalf("write file1 failed: %v", err)
	}

	// Velociraptor2: a symlink pointing to a valid 0700 directory
	targetDir := t.TempDir()
	if err := os.Chmod(targetDir, 0700); err != nil {
		t.Fatalf("chmod targetDir failed: %v", err)
	}
	link2 := filepath.Join(base, "Velociraptor2")
	if err := os.Symlink(targetDir, link2); err != nil {
		t.Fatalf("symlink link2 failed: %v", err)
	}

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, base)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := filepath.Join(base, "Velociraptor3")
	if got != expected {
		t.Errorf("expected %q, got %q", expected, got)
	}
}

func TestGetTempDirectory_BaseIsSymlink(t *testing.T) {
	realDir := t.TempDir()
	if err := os.Chmod(realDir, 0700); err != nil {
		t.Fatalf("chmod failed: %v", err)
	}

	link := filepath.Join(t.TempDir(), "base_symlink")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatalf("symlink failed: %v", err)
	}

	config_obj := config.GetDefaultConfig()
	got, err := tempfile.GetTempDirectory(config_obj, link)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != link {
		t.Errorf("expected symlinked base dir %q to be accepted, got %q", link, got)
	}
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

	// Create Velociraptor0 with 0700 owned by nobody (UID 65534 on most Linux distros)
	dir0 := filepath.Join(base, "Velociraptor0")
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

	expected := filepath.Join(base, "Velociraptor1")
	if got != expected {
		t.Errorf("expected %q (skipping wrong-UID dir), got %q", expected, got)
	}
}
