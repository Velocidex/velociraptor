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
	"syscall"
)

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
			// Even a sticky directory's owner can rename or replace
			// entries inside it and can clear the sticky bit, so an
			// untrusted owner makes the whole chain unsafe.
			return false
		}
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

// IsSecureDir verifies that path is a real directory (not a symlink),
// owned by the effective user, not writable by group or others, and
// located below a safe parent chain. Write access is checked separately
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
// world-writable directories such as /tmp are acceptable only when
// owned by a trusted user (root or the effective user).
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
		return false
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
