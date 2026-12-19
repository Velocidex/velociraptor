package tempfile

/*
  This is a workaround to the introduction of GetTempPath2 in
  Windows. The Golang standard library switched to this API in recent
  Go version https://github.com/golang/go/issues/56899

  The GetTempPath2 API ignores the TEMP environment variable and
  always returns C:\Windows\SystemTemp for system level programs. This
  causes the os.TempDir() API to ignore our configuration of the
  correct temp location.

  Since practically, we can not allow list the SystemTemp directory in
  e.g. EDR or other security products, this bug forces Velociraptor to
  write temp files in this common area ignoring the configuration
  file.

  To work around this issue we wrap all calls to temporary files and
  ignore the os.TempDir() API completely.
*/

import (
	"fmt"
	"io/ioutil"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/utils/securefile"
)

var (
	mu sync.Mutex

	g_tempdir string = os.TempDir()
)

var errNoSecureTempDir = fmt.Errorf("no secure temp directory configured")

func GetTempDir() string {
	mu.Lock()
	defer mu.Unlock()

	return g_tempdir
}

// Wrap ioutil.TempFile to ensure that temp files are always written
// in the correct directory.
func TempFile(pattern string) (f *os.File, err error) {
	dir := GetTempDir()
	if dir == "" {
		return nil, errNoSecureTempDir
	}
	// Force the temporary file to be placed in the global tempdir
	return ioutil.TempFile(dir, pattern)
}

// Wrap ioutil.TempDir to ensure that temp files are always written
// in the correct directory.
func TempDir(pattern string) (string, error) {
	dir := GetTempDir()
	if dir == "" {
		return "", errNoSecureTempDir
	}
	// Force the temporary file to be placed in the global tempdir
	return os.MkdirTemp(dir, pattern)
}

func CreateTemp(pattern string) (f *os.File, err error) {
	dir := GetTempDir()
	if dir == "" {
		return nil, errNoSecureTempDir
	}
	return os.CreateTemp(dir, pattern)
}

func setTempDir(path string) {
	mu.Lock()
	g_tempdir = path
	mu.Unlock()
}

// SetTempDir sets the global temp directory after verifying that the
// directory is secure, or creating a private directory below path.
func SetTempDir(path string) error {
	dir, err := getSecureTempDir(nil, path)
	if err != nil {
		return err
	}
	setTempDir(dir)
	return nil
}

// GetTempDirectory returns a secure directory to use for temporary
// files and tool caches.
//
// base_tempdir is tried first, then the per-user state/cache directory.
// An existing directory is used directly only if it is owned by the
// current user, is not writable by group/other and its parent chain is
// safe. If the base is safe for creating entries (e.g. root-owned
// sticky /tmp) but not itself private, a deterministic private
// subdirectory (Velociraptor0..9) is reused so tool caches survive
// restarts, with a random fallback.
func GetTempDirectory(config_obj *config_proto.Config,
	base_tempdir string) (string, error) {
	var logger *logging.LogContext
	if config_obj != nil {
		logger = logging.GetLogger(config_obj, &logging.ClientComponent)
	}
	return getSecureTempDir(logger, base_tempdir)
}

func logTempDir(logger *logging.LogContext, format string, args ...interface{}) {
	if logger != nil {
		logger.Warn(format, args...)
	}
}

// perUserTempDir returns the per-user fallback location for tools and
// temp files. It is deliberately independent of os.TempDir().
func perUserTempDir() string {
	switch runtime.GOOS {
	case "windows":
		if dir := os.Getenv("LOCALAPPDATA"); dir != "" &&
			filepath.IsAbs(dir) {
			return filepath.Join(dir, "Velociraptor", "Tools")
		}
		if dir, err := os.UserCacheDir(); err == nil && dir != "" &&
			filepath.IsAbs(dir) {
			return filepath.Join(dir, "Velociraptor", "Tools")
		}
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil && home != "" &&
			filepath.IsAbs(home) {
			return filepath.Join(home, "Library", "Application Support",
				"Velociraptor", "Tools")
		}
	default:
		if state := os.Getenv("XDG_STATE_HOME"); state != "" &&
			filepath.IsAbs(state) {
			return filepath.Join(state, "velociraptor", "tools")
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" &&
			filepath.IsAbs(home) {
			return filepath.Join(home, ".local", "state",
				"velociraptor", "tools")
		}
	}
	return ""
}

// ensureBaseDir creates a missing configured temp directory, but only
// below an existing directory that is safe for creating entries.
func ensureBaseDir(path string) bool {
	cur, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	for {
		fi, err := os.Stat(cur)
		if err == nil {
			if !fi.IsDir() || !securefile.IsBaseDirSafeForSubdir(cur) {
				return false
			}
			if err := os.MkdirAll(path, 0o700); err != nil {
				return false
			}
			_ = securefile.EnsurePrivateDirPermissions(path)
			return true
		}
		if !os.IsNotExist(err) {
			return false
		}
		next := filepath.Dir(cur)
		if next == cur {
			return false
		}
		cur = next
	}
}

func tryEnsurePrivateDir(logger *logging.LogContext, path string) (string, bool) {
	err := os.Mkdir(path, 0o700)
	if err == nil {
		if perr := securefile.EnsurePrivateDirPermissions(path); perr == nil &&
			securefile.IsSecureDir(path) && securefile.IsDirWritable(path) {
			return path, true
		}
		logTempDir(logger, "GetTempDirectory: newly created %v failed validation, removing", path)
		os.Remove(path)
		return "", false
	}
	if os.IsExist(err) {
		// Only reuse an existing directory if it passes the exact same
		// ownership and permission checks. Never chmod a directory we
		// did not create.
		if securefile.IsSecureDir(path) && securefile.IsDirWritable(path) {
			return path, true
		}
		logTempDir(logger, "GetTempDirectory: ignoring existing insecure directory %v", path)
		return "", false
	}
	logTempDir(logger, "GetTempDirectory: unable to create %v: %v", path, err)
	return "", false
}

func getSecureTempDir(logger *logging.LogContext,
	base_tempdir string) (string, error) {
	candidates := make([]string, 0, 2)
	seen := make(map[string]bool)

	addCandidate := func(path string) {
		if path == "" {
			return
		}
		path = filepath.Clean(utils.ExpandEnv(path))
		if seen[path] {
			return
		}
		seen[path] = true
		candidates = append(candidates, path)
	}

	addCandidate(base_tempdir)
	addCandidate(perUserTempDir())

	for _, tempdir := range candidates {
		tempdir = filepath.Clean(tempdir)

		if _, err := os.Stat(tempdir); os.IsNotExist(err) {
			if !ensureBaseDir(tempdir) {
				logTempDir(logger,
					"GetTempDirectory: cannot create %v safely", tempdir)
				continue
			}
		}

		// The configured location itself may already be secure (e.g.
		// /var/lib/velociraptor/tools owned by root 0755).
		if securefile.IsSecureDir(tempdir) && securefile.IsDirWritable(tempdir) {
			return tempdir, nil
		}

		if !securefile.IsBaseDirSafeForSubdir(tempdir) ||
			!securefile.IsDirWritable(tempdir) {
			logTempDir(logger,
				"GetTempDirectory: base directory %v is not safe, skipping", tempdir)
			continue
		}

		// Deterministic private subdirectories first so the tool cache
		// is reused across restarts.
		for i := 0; i < 10; i++ {
			candidate := filepath.Join(tempdir,
				fmt.Sprintf("Velociraptor%d", i))
			if dir, ok := tryEnsurePrivateDir(logger, candidate); ok {
				return dir, nil
			}
		}

		candidate := filepath.Join(tempdir,
			fmt.Sprintf("Velociraptor%x", utils.GetGUID()))
		if dir, ok := tryEnsurePrivateDir(logger, candidate); ok {
			return dir, nil
		}
	}

	return "", fmt.Errorf("unable to access or create a secure temp directory")
}

// Calling SetTempfile() will change the default directory for all
// temporary files.
func SetTempfile(config_obj *config_proto.Config) {
	if config_obj.Client != nil {
		tmpdir := ""
		logger := logging.GetLogger(config_obj, &logging.ClientComponent)

		switch runtime.GOOS {
		case "windows":
			tmpdir = config_obj.Client.TempdirWindows

		case "linux":
			tmpdir = config_obj.Client.TempdirLinux

		case "darwin":
			tmpdir = config_obj.Client.TempdirDarwin
		}

		// Expand the configured tmpdir if needed. An empty value lets
		// getSecureTempDir use the per-user fallback.
		tmpdir = utils.ExpandEnv(tmpdir)

		secure_dir, err := getSecureTempDir(logger, tmpdir)
		if err != nil {
			logger.Error("Unable to create a secure temp dir from %v: %v",
				tmpdir, err)
			// Fail closed instead of falling back to os.TempDir().
			setTempDir("")
			return
		}

		// Set the env vars the same on all platforms to be consistent
		// across OSs
		os.Setenv("TMP", secure_dir)
		os.Setenv("TEMP", secure_dir)
		os.Setenv("TMPDIR", secure_dir)

		setTempDir(secure_dir)

		logger.Info("Setting temp directory to <green>%v", secure_dir)
	}
}
