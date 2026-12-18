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

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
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

// repack() on a signed macOS binary: the signature is brought up to
// date, and a binary whose signature can't be is still written, with
// a warning, for the user to sign again.
func (self *RepackTestSuite) TestRepackMachO() {
	t := self.T()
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
	if !bytes.Contains(data, []byte("##Begin Embedded Config")) {
		t.Skip("the test binary has no embedded config to repack")
	}

	dir := t.TempDir()
	repack := func(src string) (string, string) {
		var logs bytes.Buffer
		manager, err := services.GetRepositoryManager(self.ConfigObj)
		require.NoError(t, err)
		scope := manager.BuildScope(services.ScopeBuilder{
			Config:     self.ConfigObj,
			ACLManager: acl_managers.NullACLManager{},
		})
		defer scope.Close()
		scope.SetLogger(utils.WriteLogger{Writer: &logs})

		dest := src + ".repacked"
		result := RepackFunction{}.Call(self.Ctx, scope, ordereddict.NewDict().
			Set("exe", src).
			Set("accessor", "file").
			Set("config", "autoexec:\n argv:\n  - help\n").
			Set("dest_filename", dest))
		require.Equal(t, dest, result, logs.String())
		return dest, logs.String()
	}

	good := filepath.Join(dir, "good")
	require.NoError(t, os.WriteFile(good, data, 0700))
	// Go signs darwin/arm64 binaries ad hoc, but not darwin/amd64.
	if exec.Command(codesign, "-v", good).Run() != nil {
		t.Skip("the test binary isn't signed")
	}
	dest, logs := repack(good)
	assert.Contains(t, logs, "updated the binary's ad hoc code signature")
	out, err := exec.Command(codesign, "-v", dest).CombinedOutput()
	assert.NoError(t, err, string(out))

	// A signature it can't parse: written anyway, with the warning.
	sig := bytes.Index(data, []byte{0xfa, 0xde, 0x0c, 0xc0})
	require.True(t, sig > 0)
	data[sig] = 0
	bad := filepath.Join(dir, "bad")
	require.NoError(t, os.WriteFile(bad, data, 0700))
	dest, logs = repack(bad)
	assert.Contains(t, logs, "WARN:client_repack: macOS will kill the repacked binary")
	assert.FileExists(t, dest)
}
