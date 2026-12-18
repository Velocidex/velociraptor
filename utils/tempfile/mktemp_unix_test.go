//go:build !windows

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
package tempfile

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/utils/securefile"
)

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func secureTestBase(t *testing.T) string {
	t.Helper()
	bases := []string{""}
	if runtime.GOOS == "linux" {
		bases = append(bases, "/dev/shm", "/run/lock")
	}
	for _, base := range bases {
		dir, err := os.MkdirTemp(base, "velociraptor-test-*")
		if err != nil {
			continue
		}
		chmod(t, dir, 0o700)
		if securefile.IsSecureDir(dir) {
			t.Cleanup(func() { os.RemoveAll(dir) })
			return dir
		}
		os.RemoveAll(dir)
	}
	t.Skip("no secure temp directory available for test")
	return ""
}

func TestGetTempDirectoryStickyBaseCreatesAndReuses(t *testing.T) {
	base := secureTestBase(t)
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
	base := secureTestBase(t)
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
	base := secureTestBase(t)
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
	base := secureTestBase(t)
	chmod(t, base, 0o777)

	fallbackRoot := secureTestBase(t)
	fallback := filepath.Join(fallbackRoot, "state")
	t.Setenv("XDG_STATE_HOME", fallback)

	dir, err := GetTempDirectory(nil, base)
	if err != nil {
		t.Fatalf("GetTempDirectory() = %v", err)
	}
	if dir == base || filepath.Dir(dir) == base {
		t.Fatalf("GetTempDirectory() used unsafe base: %v", dir)
	}
	want := filepath.Join(fallback, "velociraptor", "tools")
	if dir != want {
		t.Fatalf("GetTempDirectory() = %v, want per-user fallback %v", dir, want)
	}
}

func TestSetTempfileFallsBackPerUser(t *testing.T) {
	fallbackRoot := secureTestBase(t)
	state := filepath.Join(fallbackRoot, "state")
	t.Setenv("XDG_STATE_HOME", state)

	oldDir := GetTempDir()
	defer setTempDir(oldDir)
	oldTMP, hadTMP := os.LookupEnv("TMP")
	oldTEMP, hadTEMP := os.LookupEnv("TEMP")
	oldTMPDIR, hadTMPDIR := os.LookupEnv("TMPDIR")
	t.Cleanup(func() {
		restoreEnv("TMP", oldTMP, hadTMP)
		restoreEnv("TEMP", oldTEMP, hadTEMP)
		restoreEnv("TMPDIR", oldTMPDIR, hadTMPDIR)
	})

	cfg := &config_proto.Config{Client: &config_proto.ClientConfig{}}
	SetTempfile(cfg)

	want := filepath.Join(state, "velociraptor", "tools")
	if got := GetTempDir(); got != want {
		t.Fatalf("GetTempDir() = %v, want %v", got, want)
	}
	if got := os.Getenv("TMPDIR"); got != want {
		t.Fatalf("TMPDIR = %v, want %v", got, want)
	}
	if fi, err := os.Stat(want); err != nil || !fi.IsDir() {
		t.Fatalf("per-user fallback was not created: %v", err)
	}
}

func TestEmptyTempDirFailsClosed(t *testing.T) {
	oldDir := GetTempDir()
	defer setTempDir(oldDir)
	setTempDir("")

	if _, err := TempFile("tool-*"); err == nil {
		t.Fatal("TempFile() succeeded with empty temp dir")
	}
	if _, err := TempDir("tool-*"); err == nil {
		t.Fatal("TempDir() succeeded with empty temp dir")
	}
	if _, err := CreateTemp("tool-*"); err == nil {
		t.Fatal("CreateTemp() succeeded with empty temp dir")
	}
}

func restoreEnv(name, value string, wasSet bool) {
	if wasSet {
		os.Setenv(name, value)
	} else {
		os.Unsetenv(name)
	}
}
