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

const (
	VELO_TMP_PATTERN = "velo_tmp_%d"

	// Locked down directory permissions - only for the current
	// user. NOTE: these permissions only work on Non-Windows
	// platforms.
	DIR_PERMISSIONS = 0700
)

func GetTempDir() string {
	mu.Lock()
	defer mu.Unlock()

	return g_tempdir
}

// Wrap ioutil.TempFile to ensure that temp files are always written
// in the correct directory.
func TempFile(pattern string) (f *os.File, err error) {
	tmp_dir := GetTempDir()

	// Force the temporary file to be placed in the global tempdir
	return os.CreateTemp(tmp_dir, pattern)
}

// Put tmpfiles for a principal inside their own directory. This keeps
// one user's tempfiles from other users.
func TempFileForPrincipal(pattern, principal string) (f *os.File, err error) {
	tmp_dir := filepath.Join(GetTempDir(), utils.SanitizeString(principal))
	_, err = os.Lstat(tmp_dir)
	if err != nil && !os.IsExist(err) {
		err = os.Mkdir(tmp_dir, DIR_PERMISSIONS)
		if err != nil {
			return nil, err
		}
	}

	// Force the temporary file to be placed in the global tempdir
	return os.CreateTemp(tmp_dir, pattern)
}

// Wrap ioutil.TempDir to ensure that temp files are always written
// in the correct directory.
func TempDir(pattern string) (string, error) {
	// Force the temporary file to be placed in the global tempdir
	return os.MkdirTemp(GetTempDir(), pattern)
}

func TempDirForPrincipal(pattern, principal string) (string, error) {
	tmp_dir := filepath.Join(GetTempDir(), utils.SanitizeString(principal))
	_, err := os.Lstat(tmp_dir)
	if err != nil && !os.IsExist(err) {
		err = os.Mkdir(tmp_dir, DIR_PERMISSIONS)
		if err != nil {
			return "", err
		}
	}

	// Force the temporary file to be placed in the global tempdir
	return os.MkdirTemp(tmp_dir, pattern)
}

func CreateTemp(pattern string) (f *os.File, err error) {
	return os.CreateTemp(GetTempDir(), pattern)
}

// Calling SetTempfile() will change the default directory for all
// temporary files.
func SetTempfile(config_obj *config_proto.Config) {
	tmpdir := ""
	logger := logging.GetLogger(config_obj, &logging.ClientComponent)

	// For servers with a configured data store directory we prefer to
	// put the tempdir in there.
	if config_obj.Datastore != nil && config_obj.Datastore.Location != "" {
		tmpdir = filepath.Join(config_obj.Datastore.Location, "temp")
	}

	// Clients may specify where they want the tmpdir
	if tmpdir == "" && config_obj.Client != nil {
		switch runtime.GOOS {
		case "windows":
			tmpdir = config_obj.Client.TempdirWindows

		case "linux":
			tmpdir = config_obj.Client.TempdirLinux

		case "darwin":
			tmpdir = config_obj.Client.TempdirDarwin
		}
	}

	// The --tempdir flag should override any other setting if it is
	// there.
	if config_obj.Defaults != nil && config_obj.Defaults.Tempdir != "" {
		tmpdir = config_obj.Defaults.Tempdir
	}

	// Fall back to system default.
	if tmpdir == "" {
		tmpdir = os.TempDir()
	}

	// Expand the tmpdir if needed. Try very hard to create a
	// subdir in there for us to use.
	tmpdir, err := GetTempDirectory(config_obj, utils.ExpandEnv(tmpdir))
	if err != nil {
		logger.Warn("GetTempDirectory: Unable to use candidate %v: %v", tmpdir, err)

		// Try again with the default tempdir - this should work
		// unless the system is misconfigured.
		tmpdir, err = GetTempDirectory(config_obj, os.TempDir())
		if err != nil {
			// We could not create a specialized directory for us, so
			// we use the system tempdir. It is less secure but we
			// have to do something.
			tmpdir = os.TempDir()
		}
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

	for _, raw_tempdir := range candidates {
		// If the candidate is a symlink resolve the abolute path. We
		// will use that in the future so the symlink can not change
		// at runtime from under us.
		tempdir, err := resolveAbsolutePath(raw_tempdir)
		if err != nil {
			continue
		}

		// Check for a symlink for the base directory.
		stat, err := os.Lstat(tempdir)
		if err != nil {
			logger.Warn("GetTempDirectory: Unable to stat candidate %v: %v", tempdir, err)
			continue
		}

		logger.Debug("GetTempDirectory: Trying candidate %v", tempdir)

		// The provided directory is all good - we can use it.
		if stat.IsDir() && isDirSecureAndWritable(tempdir) {
			return tempdir, nil
		}

		// Try deterministic subdirectories first for cross-execution
		// caching. NOTE: Reject symlinks for these as they should be
		// fully owned by us and not set by configuration.
		for i := 0; i < 10; i++ {
			subdir := filepath.Join(tempdir, fmt.Sprintf(VELO_TMP_PATTERN, i))
			dir, ok := tryEnsurePrivateDir(subdir)
			if ok {
				return dir, nil
			}
		}

		// Fallback to a unique name.
		subdir := filepath.Join(tempdir, fmt.Sprintf(VELO_TMP_PATTERN, utils.GetGUID()))
		dir, ok := tryEnsurePrivateDir(subdir)
		if ok {
			return dir, nil
		}
	}

	return "", fmt.Errorf(
		"unable to access or create temp directory with suitable permissions: %w",
		utils.IOError)
}

func resolveAbsolutePath(p string) (string, error) {
	// 1. Resolve all symbolic links in the path
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}

	// 2. Convert to an absolute, cleaned path
	absPath, err := filepath.Abs(resolved)
	if err != nil {
		return "", err
	}

	return absPath, nil
}

func tryEnsurePrivateDir(path string) (string, bool) {
	err := os.Mkdir(path, 0700)
	if err != nil {
		// Check if we can use the directory that exists
		if os.IsExist(err) && isDirSecureAndWritable(path) {
			return path, true
		}
		return "", false
	}

	// We created the directory so we are allowed to change its permissions.
	err = EnsureDirPermissions(path)
	if err != nil {
		return "", false
	}

	// Check that it worked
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
