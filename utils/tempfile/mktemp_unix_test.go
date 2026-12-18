//go:build !windows

package tempfile

import (
	"os"
	"path/filepath"
	"testing"
)

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestGetTempDirectoryStickyBaseCreatesAndReuses(t *testing.T) {
	base := t.TempDir()
	chmod(t, base, os.ModeSticky|0o777)

	dir1, err := GetTempDirectory(nil, base)
	if err != nil {
		t.Fatalf("GetTempDirectory() = %v", err)
	}
	want := filepath.Join(base, "Velociraptor0")
	if dir1 != want {
		t.Fatalf("GetTempDirectory() = %v, want %v", dir1, want)
	}
	fi, err := os.Lstat(dir1)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("created dir mode = %o, want 700", fi.Mode().Perm())
	}

	dir2, err := GetTempDirectory(nil, base)
	if err != nil {
		t.Fatalf("GetTempDirectory() second call = %v", err)
	}
	if dir2 != dir1 {
		t.Fatalf("second call reused %v, want %v", dir2, dir1)
	}
}

func TestGetTempDirectoryUsesProtectedBase(t *testing.T) {
	base := t.TempDir()
	chmod(t, base, 0o755)

	dir, err := GetTempDirectory(nil, base)
	if err != nil {
		t.Fatalf("GetTempDirectory() = %v", err)
	}
	if dir != base {
		t.Fatalf("GetTempDirectory() = %v, want protected base %v", dir, base)
	}
}

func TestGetTempDirectorySkipsExistingInsecureSubdir(t *testing.T) {
	base := t.TempDir()
	chmod(t, base, os.ModeSticky|0o777)

	insecure := filepath.Join(base, "Velociraptor0")
	if err := os.Mkdir(insecure, 0o700); err != nil {
		t.Fatal(err)
	}
	chmod(t, insecure, 0o777)
	t.Cleanup(func() { os.Chmod(insecure, 0o700) })

	dir, err := GetTempDirectory(nil, base)
	if err != nil {
		t.Fatalf("GetTempDirectory() = %v", err)
	}
	want := filepath.Join(base, "Velociraptor1")
	if dir != want {
		t.Fatalf("GetTempDirectory() = %v, want %v", dir, want)
	}
}

func TestGetTempDirectoryRejectsNonStickyWorldWritableBase(t *testing.T) {
	base := t.TempDir()
	chmod(t, base, 0o777)

	fallback := t.TempDir()
	chmod(t, fallback, 0o700)
	t.Setenv("TMPDIR", fallback)

	dir, err := GetTempDirectory(nil, base)
	if err != nil {
		t.Fatalf("GetTempDirectory() = %v", err)
	}
	if dir == base || filepath.Dir(dir) == base {
		t.Fatalf("GetTempDirectory() used unsafe base: %v", dir)
	}
	if dir != fallback {
		t.Fatalf("GetTempDirectory() = %v, want fallback %v", dir, fallback)
	}
}
