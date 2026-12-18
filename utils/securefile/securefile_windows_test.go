//go:build windows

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
	"testing"
)

func TestVerifyFileInUserTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tool")
	data := []byte("tool-binary-content")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	h := sha256.Sum256(data)
	if err := VerifyFile(path, hex.EncodeToString(h[:])); err != nil {
		t.Fatalf("VerifyFile() in user temp directory = %v, want nil", err)
	}
}

func TestSecureCopyWithUserTempSource(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "download.tmp")
	data := []byte("downloaded-tool")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}

	h := sha256.Sum256(data)
	dest := filepath.Join(base, "cache", "tool")
	if _, err := SecureCopy(src, dest, hex.EncodeToString(h[:]), true); err != nil {
		t.Fatalf("SecureCopy() from user temp directory = %v, want nil", err)
	}
}
