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
package securefile

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func secureTestDir(t *testing.T) string {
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
		_ = os.Chmod(dir, 0o700)
		if IsSecureDir(dir) {
			t.Cleanup(func() { os.RemoveAll(dir) })
			return dir
		}
		_ = os.RemoveAll(dir)
	}
	t.Skip("no secure temp directory available for test")
	return ""
}

func TestIsSecureDir(t *testing.T) {
	dir := secureTestDir(t)
	if !IsSecureDir(dir) {
		t.Fatal("IsSecureDir() rejected an owner-only directory in a safe chain")
	}
	if !IsDirWritable(dir) {
		t.Fatal("IsDirWritable() rejected an owner-only directory")
	}
}

func TestIsSecureDirRejectsSymlink(t *testing.T) {
	dir := secureTestDir(t)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if IsSecureDir(link) {
		t.Fatal("IsSecureDir() accepted a symlink")
	}
}

func TestIsSecureDirRejectsGroupWritable(t *testing.T) {
	dir := secureTestDir(t)
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if IsSecureDir(dir) {
		t.Fatal("IsSecureDir() accepted a group writable directory")
	}
}

func TestIsSecureDirRejectsUnsafeParent(t *testing.T) {
	dir := secureTestDir(t)
	unsafe := filepath.Join(dir, "shared")
	if err := os.Mkdir(unsafe, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unsafe, 0o777); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(unsafe, 0o700)

	child := filepath.Join(unsafe, "private")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	if IsSecureDir(child) {
		t.Fatal("IsSecureDir() accepted a directory in a non-sticky world writable parent")
	}
}

func TestIsSecureDirRejectsWrongOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to change directory ownership")
	}
	dir := secureTestDir(t)
	if err := os.Chown(dir, 12345, 12345); err != nil {
		t.Fatal(err)
	}
	if IsSecureDir(dir) {
		t.Fatal("IsSecureDir() accepted a directory owned by another user")
	}
}

func TestIsBaseDirSafeForSubdirRejectsStickyUntrustedOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to change directory ownership")
	}
	dir := secureTestDir(t)
	if err := os.Chmod(dir, os.ModeSticky|0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, 12345, 12345); err != nil {
		t.Fatal(err)
	}
	if IsBaseDirSafeForSubdir(dir) {
		t.Fatal("IsBaseDirSafeForSubdir() accepted an untrusted sticky owner")
	}
}

func TestEnsurePrivateDirPermissions(t *testing.T) {
	dir := secureTestDir(t)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePrivateDirPermissions(dir); err != nil {
		t.Fatalf("EnsurePrivateDirPermissions() = %v", err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode = %o, want 700", fi.Mode().Perm())
	}
}
