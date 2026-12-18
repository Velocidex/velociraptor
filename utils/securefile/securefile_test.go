//go:build !windows

package securefile

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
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

func TestVerifyFile(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0o700)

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
	dir := t.TempDir()
	os.Chmod(dir, 0o700)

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
	dir := t.TempDir()
	os.Chmod(dir, 0o700)

	data := []byte("tool")
	path := filepath.Join(dir, "tool")
	makeFile(t, path, data, 0o660)

	if err := VerifyFile(path, testHash(data)); err == nil {
		t.Fatal("VerifyFile() accepted a group writable file")
	}
}

func TestVerifyFileRejectsUnsafeParent(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0o700)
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
	dir := t.TempDir()
	os.Chmod(dir, 0o700)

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

func TestSecureCopy(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0o700)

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
	dir := t.TempDir()
	os.Chmod(dir, 0o700)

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
	dir := t.TempDir()
	os.Chmod(dir, 0o700)

	data := []byte("downloaded-tool")
	src := filepath.Join(dir, "download.tmp")
	makeFile(t, src, data, 0o666)
	dest := filepath.Join(dir, "tool")

	if _, err := SecureCopy(src, dest, testHash(data), true); err == nil {
		t.Fatal("SecureCopy() accepted a world writable source")
	}
}

func TestMakeVerifiedCopy(t *testing.T) {
	base := t.TempDir()
	os.Chmod(base, 0o700)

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
	base := t.TempDir()
	os.Chmod(base, 0o700)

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
