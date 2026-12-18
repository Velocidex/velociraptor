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
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func testHash(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func makeFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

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

func TestVerifyFile(t *testing.T) {
	dir := secureTestDir(t)

	data := []byte("tool-binary-content")
	path := filepath.Join(dir, "tool")
	makeFile(t, path, data, 0o600)
	expected := testHash(data)

	if err := VerifyFile(path, expected); err != nil {
		t.Fatalf("VerifyFile() = %v, want nil", err)
	}
	if err := VerifyFile(path, "sha256:"+strings.ToUpper(expected)); err != nil {
		t.Fatalf("VerifyFile() with prefix = %v, want nil", err)
	}

	if err := VerifyFile(path, testHash([]byte("other"))); err == nil {
		t.Fatal("VerifyFile() accepted wrong hash")
	}
}

func TestVerifyFileRejectsSymlink(t *testing.T) {
	dir := secureTestDir(t)

	data := []byte("legitimate")
	target := filepath.Join(dir, "real")
	makeFile(t, target, data, 0o600)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	if err := VerifyFile(link, testHash(data)); err == nil {
		t.Fatal("VerifyFile() accepted a symlink")
	}
}

func TestVerifyFileRejectsGroupWritableFile(t *testing.T) {
	dir := secureTestDir(t)

	data := []byte("tool")
	path := filepath.Join(dir, "tool")
	makeFile(t, path, data, 0o660)

	if err := VerifyFile(path, testHash(data)); err == nil {
		t.Fatal("VerifyFile() accepted a group writable file")
	}
}

func TestVerifyFileRejectsUnsafeParent(t *testing.T) {
	dir := secureTestDir(t)
	unsafe := filepath.Join(dir, "shared")
	if err := os.Mkdir(unsafe, 0o700); err != nil {
		t.Fatal(err)
	}
	os.Chmod(unsafe, 0o777)

	data := []byte("tool")
	path := filepath.Join(unsafe, "tool")
	makeFile(t, path, data, 0o600)

	if err := VerifyFile(path, testHash(data)); err == nil {
		t.Fatal("VerifyFile() accepted a file in a non-sticky world writable dir")
	}
	os.Chmod(unsafe, 0o700)
}

func TestVerifyFileRejectsWrongOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to create a file with another owner")
	}
	dir := secureTestDir(t)

	data := []byte("tool")
	path := filepath.Join(dir, "tool")
	makeFile(t, path, data, 0o600)
	if err := os.Chown(path, 12345, 12345); err != nil {
		t.Fatal(err)
	}

	if err := VerifyFile(path, testHash(data)); err == nil {
		t.Fatal("VerifyFile() accepted a file owned by another user")
	}
}

func TestVerifyFileRejectsStickyUntrustedOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to change directory ownership")
	}
	dir := secureTestDir(t)
	os.Chmod(dir, os.ModeSticky|0o777)
	if err := os.Chown(dir, 12345, 12345); err != nil {
		t.Fatal(err)
	}

	data := []byte("tool")
	path := filepath.Join(dir, "tool")
	makeFile(t, path, data, 0o600)
	if err := os.Chown(path, os.Geteuid(), os.Getegid()); err != nil {
		t.Fatal(err)
	}

	if err := VerifyFile(path, testHash(data)); err == nil {
		t.Fatal("VerifyFile() accepted an untrusted sticky directory owner")
	}
	if IsBaseDirSafeForSubdir(dir) {
		t.Fatal("IsBaseDirSafeForSubdir() accepted an untrusted sticky owner")
	}
}

func TestSecureCopy(t *testing.T) {
	dir := secureTestDir(t)

	data := []byte("downloaded-tool")
	src := filepath.Join(dir, "download.tmp")
	makeFile(t, src, data, 0o600)
	dest := filepath.Join(dir, "cache", "tool")

	out, err := SecureCopy(src, dest, testHash(data), true)
	if err != nil {
		t.Fatalf("SecureCopy() = %v", err)
	}
	if out != dest {
		t.Fatalf("SecureCopy() returned %v, want %v", out, dest)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(data) {
		t.Fatalf("dest content = %q, want %q", got, data)
	}
	fi, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("dest mode = %o, want 700", fi.Mode().Perm())
	}
}

func TestSecureCopyRejectsMismatchWithoutWritingDest(t *testing.T) {
	dir := secureTestDir(t)

	data := []byte("downloaded-tool")
	src := filepath.Join(dir, "download.tmp")
	makeFile(t, src, data, 0o600)
	dest := filepath.Join(dir, "tool")

	if _, err := SecureCopy(src, dest, testHash([]byte("wrong")), true); err == nil {
		t.Fatal("SecureCopy() accepted wrong hash")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("destination created despite hash mismatch: %v", err)
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".velociraptor-verify-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("temp files left behind: %v", matches)
	}
}

func TestSecureCopyRejectsInsecureSource(t *testing.T) {
	dir := secureTestDir(t)

	data := []byte("downloaded-tool")
	src := filepath.Join(dir, "download.tmp")
	makeFile(t, src, data, 0o666)
	dest := filepath.Join(dir, "tool")

	if _, err := SecureCopy(src, dest, testHash(data), true); err == nil {
		t.Fatal("SecureCopy() accepted a world writable source")
	}
}

func TestMakeVerifiedCopy(t *testing.T) {
	base := secureTestDir(t)

	data := []byte("verified-exec")
	src := filepath.Join(base, "mytool")
	makeFile(t, src, data, 0o600)

	copyPath, cleanup, err := MakeVerifiedCopy(base, src, testHash(data))
	if err != nil {
		t.Fatalf("MakeVerifiedCopy() = %v", err)
	}
	if filepath.Base(copyPath) != "mytool" {
		t.Fatalf("copy basename = %v, want mytool", filepath.Base(copyPath))
	}
	if filepath.Dir(copyPath) == base {
		t.Fatal("copy was placed directly in base dir instead of private dir")
	}

	got, err := os.ReadFile(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(data) {
		t.Fatalf("copy content = %q, want %q", got, data)
	}

	fi, err := os.Lstat(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	if int(st.Uid) != os.Geteuid() {
		t.Fatalf("copy owner = %d, want %d", st.Uid, os.Geteuid())
	}

	cleanup()
	if _, err := os.Stat(filepath.Dir(copyPath)); !os.IsNotExist(err) {
		t.Fatalf("cleanup did not remove private dir: %v", err)
	}
}

func TestMakeVerifiedCopyRejectsMismatch(t *testing.T) {
	base := secureTestDir(t)

	src := filepath.Join(base, "tool")
	makeFile(t, src, []byte("data"), 0o600)

	_, cleanup, err := MakeVerifiedCopy(base, src, testHash([]byte("nope")))
	if err == nil {
		cleanup()
		t.Fatal("MakeVerifiedCopy() accepted wrong hash")
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "velociraptor-verify-") {
			t.Fatalf("leftover private dir %v", e.Name())
		}
	}
}

func TestMakeVerifiedCopyRejectsEmptyBase(t *testing.T) {
	dir := secureTestDir(t)
	src := filepath.Join(dir, "tool")
	data := []byte("data")
	makeFile(t, src, data, 0o600)

	if _, _, err := MakeVerifiedCopy("", src, testHash(data)); err == nil {
		t.Fatal("MakeVerifiedCopy() accepted an empty base dir")
	}
}

func TestPruneInvalidFileRemovesWrongHash(t *testing.T) {
	dir := secureTestDir(t)
	path := filepath.Join(dir, "tool")
	makeFile(t, path, []byte("corrupt"), 0o600)

	pruned, err := PruneInvalidFile(path, testHash([]byte("expected")))
	if err != nil {
		t.Fatalf("PruneInvalidFile() = %v", err)
	}
	if !pruned {
		t.Fatal("PruneInvalidFile() did not prune wrong hash")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("invalid file still exists: %v", err)
	}
}

func TestPruneInvalidFileKeepsValidFile(t *testing.T) {
	dir := secureTestDir(t)
	data := []byte("valid")
	path := filepath.Join(dir, "tool")
	makeFile(t, path, data, 0o600)

	pruned, err := PruneInvalidFile(path, testHash(data))
	if err != nil {
		t.Fatalf("PruneInvalidFile() = %v", err)
	}
	if pruned {
		t.Fatal("PruneInvalidFile() pruned valid file")
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("valid file removed: %v", err)
	}
}

func TestPruneInvalidFileRemovesSymlinkOnly(t *testing.T) {
	dir := secureTestDir(t)
	target := filepath.Join(dir, "target")
	makeFile(t, target, []byte("valid"), 0o600)
	link := filepath.Join(dir, "tool")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	pruned, err := PruneInvalidFile(link, testHash([]byte("valid")))
	if err != nil {
		t.Fatalf("PruneInvalidFile() = %v", err)
	}
	if !pruned {
		t.Fatal("PruneInvalidFile() did not prune invalid symlink")
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("symlink still exists: %v", err)
	}
	if _, err := os.Lstat(target); err != nil {
		t.Fatalf("symlink target removed: %v", err)
	}
}

func TestPruneInvalidFileRefusesDirectory(t *testing.T) {
	dir := secureTestDir(t)
	path := filepath.Join(dir, "cache-dir")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}

	pruned, err := PruneInvalidFile(path, testHash([]byte("expected")))
	if err == nil {
		t.Fatal("PruneInvalidFile() accepted a directory")
	}
	if pruned {
		t.Fatal("PruneInvalidFile() reported pruning a directory")
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("directory removed: %v", err)
	}
}

func TestPruneInvalidFileRejectsMalformedHash(t *testing.T) {
	dir := secureTestDir(t)
	path := filepath.Join(dir, "tool")
	makeFile(t, path, []byte("corrupt"), 0o600)

	pruned, err := PruneInvalidFile(path, "")
	if err == nil {
		t.Fatal("PruneInvalidFile() accepted an empty hash")
	}
	if pruned {
		t.Fatal("PruneInvalidFile() reported pruning with invalid hash")
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("file removed despite invalid hash: %v", err)
	}
}

func TestPruneInvalidFileMissingIsNotError(t *testing.T) {
	dir := secureTestDir(t)
	path := filepath.Join(dir, "missing")

	pruned, err := PruneInvalidFile(path, testHash([]byte("expected")))
	if err != nil {
		t.Fatalf("PruneInvalidFile() missing file = %v", err)
	}
	if pruned {
		t.Fatal("PruneInvalidFile() reported pruning missing file")
	}
}
