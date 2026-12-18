package tempfile

/*
  This is a workaround to the introduction of GetTempPath2 in
  Windows. The Golang standard library switched to this API in recent
  Go version https://github.com/golang/go/issues/56899

  The GetTempPath2 API ignores the TEMP environment variable and
  always returns C:\Windows\SystemTemp for system level programs. This
  causes the os.TempDir() API to ignore our configuration of the
  correct temp location.

  Since practically, we can not allowlist the SystemTemp directory in
  e.g. EDR or other security products, this bug forces Velociraptor to
  write temp files in this common area ignoring the configuration
  file.

  To work around this issue we wrap all calls to temporary files and
  ignore the os.TempDir() API completely.
*/

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/utils"
)

var (
	mu sync.Mutex

	g_tempdir string = os.TempDir()
)

func GetTempDir() string {
	mu.Lock()
	defer mu.Unlock()

	return g_tempdir
}

// Wrap ioutil.TempFile to ensure that temp files are always written
// in the correct directory.
func TempFile(pattern string) (f *os.File, err error) {
	// Force the temporary file to be placed in the global tempdir
	return os.CreateTemp(GetTempDir(), pattern)
}

// Wrap ioutil.TempDir to ensure that temp files are always written
// in the correct directory.
func TempDir(pattern string) (string, error) {
	// Force the temporary file to be placed in the global tempdir
	return os.MkdirTemp(GetTempDir(), pattern)
}

func CreateTemp(pattern string) (f *os.File, err error) {
	return os.CreateTemp(GetTempDir(), pattern)
}

func SetTempDir(path string) error {
	mu.Lock()
	defer mu.Unlock()

	// Try to create a file in the directory to make sure we have
	// permissions and the directory exists.
	tmpfile, err := os.CreateTemp(path, "tmp")
	if err != nil {
		return fmt.Errorf("While testing tempdir %v: %v", path, err)
	}
	tmpfile.Close()

	defer os.Remove(tmpfile.Name())

	g_tempdir = path

	return nil
}

// Calling SetTempfile() will change the default directory for all
// temporary files.
func SetTempfile(config_obj *config_proto.Config) {
	if config_obj.Client != nil {
		tmpdir := ""
		logger := logging.GetLogger(config_obj, &logging.ClientComponent)

		// We must set some temp directory that is reasonable even if
		// the config does not specify.
		switch runtime.GOOS {
		case "windows":
			tmpdir = config_obj.Client.TempdirWindows

		case "linux":
			tmpdir = config_obj.Client.TempdirLinux

		case "darwin":
			tmpdir = config_obj.Client.TempdirDarwin

		}

		// Fall back to system default
		if tmpdir == "" {
			tmpdir = os.TempDir()
		}

		// Expand the tmpdir if needed. Try very hard to create a
		// subdir in there for us to use.
		tmpdir, err := GetTempDirectory(config_obj, utils.ExpandEnv(tmpdir))
		if err != nil {
			// We could not create a specialized directory for us, so
			// we use the system tempdir. It is less secure but we
			// have to do something.
			tmpdir = os.TempDir()
		}

		// Set the env vars the same on all platforms to be consistent
		// across OSs
		os.Setenv("TMP", tmpdir)
		os.Setenv("TEMP", tmpdir)
		os.Setenv("TMPDIR", tmpdir)

		mu.Lock()
		g_tempdir = tmpdir
		mu.Unlock()

		logger.Info("Setting temp directory to <green>%v", tmpdir)
	}
}

// Try very hard to get a temporary directory to use. This function
// verifies that the directory exists, is writable and has suitable
// permissions. The fallback is the system temp directory
// C:\Windows\SystemTemp
func GetTempDirectory(
	config_obj *config_proto.Config, base_tempdir string) (string, error) {

	logger := logging.GetLogger(config_obj, &logging.ClientComponent)

	// Try the base directory or the default system dir
	candidates := []string{base_tempdir}
	def := os.TempDir()
	if def != base_tempdir {
		candidates = append(candidates, def)
	}

	for _, tempdir := range candidates {
		// Use os.Stat for the base dir in case it's a legitimate
		// symlink (e.g., /tmp on macOS).
		stat, err := os.Stat(tempdir)
		if err != nil || !stat.IsDir() {
			logger.Warn("GetTempDirectory: Unable to stat candidate %v: %v", tempdir, err)
			continue
		}

		// The provided directory is all good - we can use it.
		if isDirSecureAndWritable(tempdir) {
			return tempdir, nil
		}

		// Try deterministic subdirectories first for cross-execution
		// caching.
		for i := 0; i < 10; i++ {
			subdir := filepath.Join(tempdir, fmt.Sprintf("Velociraptor%d", i))
			dir, ok := tryEnsurePrivateDir(subdir)
			if ok {
				return dir, nil
			}
		}

		// Fallback to a unique name.
		subdir := filepath.Join(tempdir, fmt.Sprintf("Velociraptor%d", utils.GetGUID()))
		if dir, ok := tryEnsurePrivateDir(subdir); ok {
			return dir, nil
		}
	}

	return "", fmt.Errorf(
		"unable to access or create temp directory with suitable permissions: %w",
		utils.IOError)
}

func tryEnsurePrivateDir(path string) (string, bool) {
	err := os.Mkdir(path, 0700)
	if err != nil {
		// Check if we can use the directory that exists
		if os.IsExist(err) {
			if err == nil && isDirSecureAndWritable(path) {
				return path, true
			}
		}
		return "", false
	}

	// We created the directory so we are allowed to change its permissions.
	err = ensureDirPermissions(path)
	if err != nil {
		return "", false
	}

	if isDirSecureAndWritable(path) {
		return path, true
	}
	return "", false
}

// isDirWritable verifies we can actually create and remove a file in dir.
func isDirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".write_test_*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}
