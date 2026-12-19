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
	"testing"
)

func TestSecureDirInUserTemp(t *testing.T) {
	dir := t.TempDir()
	if !IsSecureDir(dir) {
		t.Fatal("IsSecureDir() rejected the user temp directory")
	}
	if !IsBaseDirSafeForSubdir(dir) {
		t.Fatal("IsBaseDirSafeForSubdir() rejected the user temp directory")
	}
	if !IsDirWritable(dir) {
		t.Fatal("IsDirWritable() rejected the user temp directory")
	}
}

func TestEnsurePrivateDirPermissions(t *testing.T) {
	dir := t.TempDir()
	if err := EnsurePrivateDirPermissions(dir); err != nil {
		t.Fatalf("EnsurePrivateDirPermissions() = %v", err)
	}
	if !IsSecureDir(dir) {
		t.Fatal("IsSecureDir() rejected a directory after restricting its DACL")
	}
	if !IsDirWritable(dir) {
		t.Fatal("IsDirWritable() rejected a directory after restricting its DACL")
	}
}
