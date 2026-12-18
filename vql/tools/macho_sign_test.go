package tools

import (
	"bytes"
	"debug/macho"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResignMachONotMachO(t *testing.T) {
	signed, err := ResignMachO([]byte("MZ\x90\x00 a PE file, or anything else"))
	assert.NoError(t, err)
	assert.False(t, signed)

	signed, err = ResignMachO(nil)
	assert.NoError(t, err)
	assert.False(t, signed)
}

// A Developer ID signature can't be brought up to date without
// Apple's key: say so rather than leave a binary that gets killed.
func TestResignMachODeveloperID(t *testing.T) {
	be := binary.BigEndian
	cms := make([]byte, 16) // a blob wrapper with something in it
	be.PutUint32(cms, csMagicBlobWrapper)
	be.PutUint32(cms[4:], uint32(len(cms)))

	sig := make([]byte, 20)
	be.PutUint32(sig, csMagicEmbeddedSignature)
	be.PutUint32(sig[8:], 1)
	be.PutUint32(sig[12:], csSlotSignature)
	be.PutUint32(sig[16:], uint32(len(sig)))
	sig = append(sig, cms...)
	be.PutUint32(sig[4:], uint32(len(sig)))

	assert.ErrorIs(t, resignBlob(nil, sig), errDeveloperIDSigned)
}

// The test binary itself is ad hoc signed on Apple Silicon. Change a
// page the signature covers, as repacking does, and check codesign
// takes the updated signature.
func TestResignMachO(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("needs a signed Mach-O binary and codesign")
	}
	codesign, err := exec.LookPath("codesign")
	if err != nil {
		t.Skip("no codesign")
	}

	exe, err := os.Executable()
	require.NoError(t, err)
	data, err := os.ReadFile(exe)
	require.NoError(t, err)

	f, err := macho.NewFile(bytes.NewReader(data))
	require.NoError(t, err)
	text := f.Section("__text")
	require.NotNil(t, text)
	f.Close()

	path := filepath.Join(t.TempDir(), "binary")
	write := func() {
		require.NoError(t, os.WriteFile(path, data, 0700))
	}
	write()
	if exec.Command(codesign, "-v", path).Run() != nil {
		t.Skip("the test binary isn't signed")
	}

	// Change a byte of code: the signature no longer holds.
	data[uint64(text.Offset)+text.Size/2] ^= 0xff
	write()
	assert.Error(t, exec.Command(codesign, "-v", path).Run())

	signed, err := ResignMachO(data)
	require.NoError(t, err)
	assert.True(t, signed)
	write()
	out, err := exec.Command(codesign, "-v", path).CombinedOutput()
	assert.NoError(t, err, string(out))
}
