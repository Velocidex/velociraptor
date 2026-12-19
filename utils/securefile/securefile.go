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
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// normalizeHash validates that expectedHash is a plain hex sha256
// digest (optionally prefixed with "sha256:") and returns it lower-cased.
func normalizeHash(expected string) (string, error) {
	expected = strings.TrimSpace(expected)
	expected = strings.TrimPrefix(strings.ToLower(expected), "sha256:")
	if len(expected) != sha256.Size*2 {
		return "", fmt.Errorf("invalid sha256 hash %q", expected)
	}
	if _, err := hex.DecodeString(expected); err != nil {
		return "", fmt.Errorf("invalid sha256 hash %q: %w", expected, err)
	}
	return expected, nil
}

func hashMatches(f *os.File, expectedHash string) (string, error) {
	expected, err := normalizeHash(expectedHash)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hashing failed: %w", err)
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if actual != expected {
		return actual, fmt.Errorf("hash mismatch: expected %s got %s",
			expected, actual)
	}
	return actual, nil
}

// VerifyFile checks that path is a regular file, owned by the current
// user, not modifiable by unprivileged users and located below a
// directory chain which is protected from unprivileged modification.
// It then hashes the *opened* file and compares it to expectedHash.
func VerifyFile(path string, expectedHash string) error {
	f, err := openNoFollow(path)
	if err != nil {
		return fmt.Errorf("open %v: %w", path, err)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %v: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%v is not a regular file", path)
	}
	if err := verifyOpenedFile(f, path, fi); err != nil {
		return err
	}
	if err := verifyParentChain(path); err != nil {
		return err
	}

	_, err = hashMatches(f, expectedHash)
	return err
}

// PruneInvalidFile removes path when it no longer passes VerifyFile.
// It only deletes a regular file or a symlink at that exact path; it
// never follows symlinks and never removes directories or other file
// types. A valid cached file is left untouched. The returned boolean
// reports whether a stale entry was removed.
func PruneInvalidFile(path string, expectedHash string) (bool, error) {
	if _, err := normalizeHash(expectedHash); err != nil {
		return false, err
	}
	if err := VerifyFile(path, expectedHash); err == nil {
		return false, nil
	}

	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("inspect cache entry %v: %w", path, err)
	}
	if fi.IsDir() {
		return false, fmt.Errorf("refusing to prune directory %v", path)
	}
	if !fi.Mode().IsRegular() && fi.Mode()&os.ModeSymlink == 0 {
		return false, fmt.Errorf("refusing to prune non-regular file %v", path)
	}
	if err := os.Remove(path); err != nil {
		return false, fmt.Errorf("remove invalid cache file %v: %w", path, err)
	}
	return true, nil
}

// SecureCopy copies srcPath to destPath atomically (write to a temp
// file in the same directory, hash while copying, verify hash, sync,
// `chmod` and rename). The destination is never left containing partial
// or unverified content.
func SecureCopy(srcPath, destPath, expectedHash string, executable bool) (string, error) {
	src, err := openNoFollow(srcPath)
	if err != nil {
		return "", fmt.Errorf("open source %v: %w", srcPath, err)
	}
	defer src.Close()

	fi, err := src.Stat()
	if err != nil {
		return "", fmt.Errorf("stat source %v: %w", srcPath, err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("source %v is not a regular file", srcPath)
	}
	if err := verifyOpenedFile(src, srcPath, fi); err != nil {
		return "", err
	}
	if err := verifyParentChain(srcPath); err != nil {
		return "", err
	}

	expected, err := normalizeHash(expectedHash)
	if err != nil {
		return "", err
	}

	destPath = filepath.Clean(destPath)
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create destination directory %v: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".velociraptor-verify-*")
	if err != nil {
		return "", fmt.Errorf("create temp file in %v: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpPath)
	}

	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return "", err
	}

	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), src); err != nil {
		cleanup()
		return "", fmt.Errorf("copy %v to %v: %w", srcPath, destPath, err)
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if actual != expected {
		cleanup()
		return "", fmt.Errorf(
			"hash mismatch copying %v: expected %s got %s",
			srcPath, expected, actual)
	}

	if err := tmp.Sync(); err != nil {
		cleanup()
		return "", fmt.Errorf("sync %v: %w", tmpPath, err)
	}

	mode := os.FileMode(0o600)
	if executable {
		mode = 0o700
	}
	if err := tmp.Chmod(mode); err != nil {
		cleanup()
		return "", err
	}

	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return "", fmt.Errorf("close %v: %w", tmpPath, err)
	}

	if err := os.Rename(tmpPath, destPath); err != nil {
		os.Remove(tmpPath)
		return "", fmt.Errorf("rename %v to %v: %w", tmpPath, destPath, err)
	}

	return destPath, nil
}

// IsDirWritable tests that files can actually be created in dir.
func IsDirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".velociraptor-write-test-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}
