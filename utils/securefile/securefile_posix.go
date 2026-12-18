//go:build !windows

package securefile

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

// isTrustedOwner reports whether uid is the current effective user or
// root. Root can always modify files; our own user is by definition
// trusted to manage our own cache.
func isTrustedOwner(uid int, euid int) bool {
	return uid == euid || uid == 0
}

func parentChainSafe(startDir string) bool {
	euid := os.Geteuid()
	cur, err := filepath.Abs(startDir)
	if err != nil {
		return false
	}
	for {
		fi, err := os.Stat(cur)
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
			// Allow shared sticky directories such as /tmp even if
			// they are owned by a system account such as nobody.
			// Entries we create are owned by euid, so other users can
			// not rename them; only the directory owner could, and
			// exec-time verification guards against a swapped file.
			if !sticky || perm&0o022 == 0 {
				return false
			}
		} else if perm&0o022 != 0 && !sticky {
			return false
		}
		next := filepath.Dir(cur)
		if next == cur {
			return true
		}
		cur = next
	}
}

func verifyParentChain(path string) error {
	if !parentChainSafe(filepath.Dir(path)) {
		return fmt.Errorf("parent directory chain of %v is not secure", path)
	}
	return nil
}

func verifyOpenedFile(f *os.File, path string, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("unable to inspect ownership of %v", path)
	}
	euid := os.Geteuid()
	if int(st.Uid) != euid {
		return fmt.Errorf("%v is owned by uid %d, expected %d",
			path, st.Uid, euid)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf(
			"%v is writable by group or others (mode %v)",
			path, fi.Mode().Perm())
	}
	return nil
}

// IsSecureDir verifies that path is a real directory (not a symlink),
// owned by the effective user, not writable by group or others, and
// located below a safe parent chain. Writability is checked separately
// with IsDirWritable.
func IsSecureDir(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	if int(st.Uid) != os.Geteuid() {
		return false
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return false
	}
	return parentChainSafe(filepath.Dir(path))
}

// IsBaseDirSafeForSubdir verifies that a new directory created inside
// path cannot be renamed or replaced by an unprivileged user. Sticky
// world-writable directories such as /tmp are acceptable.
func IsBaseDirSafeForSubdir(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	euid := os.Geteuid()
	mode := fi.Mode()
	perm := mode.Perm()
	sticky := mode&os.ModeSticky != 0
	if !isTrustedOwner(int(st.Uid), euid) {
		if !sticky || perm&0o022 == 0 {
			return false
		}
	}
	if perm&0o022 != 0 && !sticky {
		return false
	}
	return parentChainSafe(filepath.Dir(path))
}

// EnsurePrivateDirPermissions restricts path to the effective user.
func EnsurePrivateDirPermissions(path string) error {
	return os.Chmod(path, 0o700)
}

// SealDir removes write permission from path so that its entries can
// not be added or removed while a verified copy is executing.
func SealDir(path string) error {
	return os.Chmod(path, 0o500)
}

// UnsealDir restores write permission so cleanup can remove the dir.
func UnsealDir(path string) error {
	return os.Chmod(path, 0o700)
}
