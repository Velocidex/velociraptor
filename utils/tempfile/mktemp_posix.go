//go:build unix
// +build unix

package tempfile

import (
	"os"
	"syscall"
)

func isDirSecureAndWritable(path string) bool {
	stat, err := os.Lstat(path)
	if err != nil || !stat.IsDir() {
		return false
	}

	if stat.Mode().Perm() != 0700 {
		return false
	}

	sysStat, ok := stat.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}

	// Verify the directory is owned by the effective UID of this
	// process.
	if sysStat.Uid != uint32(os.Geteuid()) {
		return false
	}

	return isDirWritable(path)
}

func ensureDirPermissions(_ string) error {
	return nil
}
