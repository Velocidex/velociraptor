//go:build unix
// +build unix

package tempfile

import (
	"os"
	"path/filepath"
	"syscall"
)

func isDirSecureAndWritable(path string) bool {
	stat, err := os.Lstat(path)
	if err != nil || !stat.IsDir() {
		return false
	}

	// Directory must not be writable by anyone else.
	if stat.Mode().Perm() != DIR_PERMISSIONS {
		return false
	}

	// Verify the directory is owned by the effective UID of this
	// process.
	if !parentChainSafe(path) {
		return false
	}

	return isDirWritable(path)
}

// isTrustedOwner reports whether uid is the current effective user or
// root. Root can always modify files; our own user is by definition
// trusted to manage our own cache.
func isTrustedOwner(uid int, euid int) bool {
	return uid == euid || uid == 0
}

// Check the parent directories for trusted owners and permissions.
func parentChainSafe(startDir string) bool {
	euid := os.Geteuid()
	cur, err := filepath.Abs(startDir)
	if err != nil {
		return false
	}
	for {
		fi, err := os.Lstat(cur)
		if err != nil || !fi.IsDir() {
			return false
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return false
		}
		mode := fi.Mode()
		perm := mode.Perm()
		sticky := mode&os.ModeSticky != 0
		if !isTrustedOwner(int(st.Uid), euid) {
			// Even a sticky directory's owner can rename or replace
			// entries inside it and can clear the sticky bit, so an
			// untrusted owner makes the whole chain unsafe.
			return false
		}

		// Parent directories may be writable readable but not
		// writable.
		if perm&0o022 != 0 && !sticky {
			return false
		}
		next := filepath.Dir(cur)
		if next == cur {
			return true
		}
		cur = next
	}
}

func EnsureDirPermissions(path string) error {
	return os.Chmod(path, DIR_PERMISSIONS)
}
