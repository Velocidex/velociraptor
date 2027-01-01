package config

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"

	"github.com/go-errors/errors"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/services/writeback"
	"www.velocidex.com/golang/velociraptor/utils"
)

var (
	silentError = errors.New("Silent")

	embedded_re = regexp.MustCompile(`#{3}<Begin Embedded Config>\r?\n`)

	EmbeddedFile = ""
)

// A hard error causes the loader to stop immediately.
type HardError struct {
	Err error
}

func (self HardError) Error() string {
	return self.Err.Error()
}

type loaderFunction struct {
	name        string
	loader_func func(self *Loader) (*config_proto.Config, error)
}

type configMutator struct {
	name                string
	config_mutator_func func(self *config_proto.Config) error
}

type validatorFunction struct {
	name      string
	validator func(self *Loader, config_obj *config_proto.Config) error
}

type Loader struct {
	verbose, use_writeback, required_logging bool

	loaders         []loaderFunction
	config_mutators []configMutator
	validators      []validatorFunction

	// Functions with side effects will be run only if the loader is
	// not readonly.
	readonly bool

	logger *logging.LogContext
}

func (self *Loader) WithReadonly() *Loader {
	self = self.Copy()
	self.readonly = true
	return self
}

func (self *Loader) WithTempdir(tmpdir string) *Loader {
	if tmpdir == "" {
		return self
	}

	self = self.Copy()
	self.validators = append(self.validators, validatorFunction{
		name: "WithTempdir",
		validator: func(self *Loader, config_obj *config_proto.Config) error {
			if config_obj.Defaults == nil {
				config_obj.Defaults = &config_proto.Defaults{}
			}
			config_obj.Defaults.Tempdir = tmpdir
			return nil
		}})
	return self
}

func (self *Loader) WithLogFile(filename string) *Loader {
	if filename == "" {
		return self
	}

	self = self.Copy()
	self.validators = append(self.validators, validatorFunction{
		name: "WithLogFile",
		validator: func(self *Loader, config_obj *config_proto.Config) error {
			if self.readonly {
				return nil
			}

			err := logging.AddLogFile(filename)
			if err != nil {
				return HardError{err}
			}
			return nil
		}})
	return self
}

func (self *Loader) WithRequiredFrontend() *Loader {
	self = self.Copy()
	self.validators = append(self.validators, validatorFunction{
		name: "WithRequiredFrontend",
		validator: func(self *Loader, config_obj *config_proto.Config) error { //
			if !IsFrontend(config_obj) {
				return errors.New("Frontend config is required")
			}
			return nil
		}})
	return self
}

func (self *Loader) WithRequiredClient() *Loader {
	self = self.Copy()
	self.validators = append(self.validators, validatorFunction{
		name: "WithRequiredClient",
		validator: func(self *Loader, config_obj *config_proto.Config) error {
			if !IsClient(config_obj) {
				return errors.New("Client config is required")
			}
			return nil
		}})
	return self
}

// Check that we are running as the correct user. This is critical
// when using the FileBaseDataStore because any files we accidentally
// create as the wrong user will not be readable by the frontend.
func (self *Loader) WithRequiredUser() *Loader {
	self = self.Copy()
	self.validators = append(self.validators, validatorFunction{
		name: "WithRequiredUser",
		validator: func(self *Loader, config_obj *config_proto.Config) error {
			if config_obj.Datastore == nil ||
				config_obj.Datastore.Implementation != "FileBaseDataStore" {
				return nil
			}

			if config_obj.Frontend == nil ||
				config_obj.Frontend.RunAsUser == "" {
				return nil
			}

			user, err := user.Current()
			if err != nil {
				return err
			}

			if user.Username != config_obj.Frontend.RunAsUser {
				return fmt.Errorf(
					"Velociraptor should be running as the '%s' user but you are '%s'. "+
						"Please change user with sudo first.",
					config_obj.Frontend.RunAsUser, user.Username)
			}
			return nil
		}})
	return self
}

func (self *Loader) WithRequiredCA() *Loader {
	self = self.Copy()
	self.validators = append(self.validators, validatorFunction{
		name: "WithRequiredCA",
		validator: func(self *Loader, config_obj *config_proto.Config) error {
			if config_obj.CA == nil || config_obj.CA.PrivateKey == "" {
				return errors.New("Config with valid CA is required")
			}
			return nil
		}})
	return self
}

func (self *Loader) WithVerbose(verbose bool) *Loader {
	self = self.Copy()
	self.verbose = verbose
	return self
}

// If this is set we require logging to be properly
// initialized. Without this logging is directed to stderr only.
func (self *Loader) WithRequiredLogging() *Loader {
	self = self.Copy()
	self.required_logging = true
	return self
}

func (self *Loader) WithWriteback() *Loader {
	self = self.Copy()
	self.use_writeback = true
	return self
}

func (self *Loader) WithConfigMutator(
	name string,
	mutator func(self *config_proto.Config) error) *Loader {
	self = self.Copy()
	self.config_mutators = append(self.config_mutators, configMutator{
		name:                name,
		config_mutator_func: mutator,
	})
	return self
}

func (self *Loader) WithCustomValidator(
	name string,
	validator func(config_obj *config_proto.Config) error) *Loader {
	self = self.Copy()
	self.validators = append(self.validators, validatorFunction{
		name: name,
		validator: func(self *Loader, config_obj *config_proto.Config) error {
			return validator(config_obj)
		}})
	return self
}

func (self *Loader) WithNullLoader() *Loader {
	self = self.Copy()
	self.loaders = append(self.loaders, loaderFunction{
		name: "WithNullLoader",
		loader_func: func(self *Loader) (*config_proto.Config, error) {
			self.Log("Setting empty config")
			return &config_proto.Config{}, nil
		}})
	return self
}

func (self *Loader) WithFileLoader(filename string) *Loader {
	if filename == "" {
		return self
	}

	self = self.Copy()
	self.loaders = append(self.loaders, loaderFunction{
		name: "WithFileLoader",
		loader_func: func(self *Loader) (*config_proto.Config, error) {
			self.Log("Loading config from file %v", filename)
			result, err := read_config_from_file(filename)
			if err != nil {
				// If a filename is specified but it
				// does not exist or invalid stop
				// searching immediately.
				return result, HardError{
					fmt.Errorf("FileLoader: %w", err),
				}
			}
			return result, nil
		}})

	return self
}

// Try to load it from the filename if it exists.
func (self *Loader) WithOptionalFileLoader(filename string) *Loader {
	if filename == "" {
		return self
	}

	_, err := os.Lstat(filename)
	if err != nil {
		return self
	}

	self = self.Copy()
	self.loaders = append(self.loaders, loaderFunction{
		name: "WithOptionalFileLoader",
		loader_func: func(self *Loader) (*config_proto.Config, error) {
			res, err := read_config_from_file(filename)
			if err == nil {
				self.Log("Loaded config from file %v", filename)
			}
			return res, err
		}})

	return self
}

func (self *Loader) WithLiteralLoader(serialized []byte) *Loader {
	if len(serialized) > 0 {
		self = self.Copy()
		self.loaders = append(self.loaders, loaderFunction{
			name: "WithLiteralLoader",
			loader_func: func(self *Loader) (*config_proto.Config, error) {
				self.Log("Loading constant config")
				result := &config_proto.Config{}
				err := utils.YamlUnmarshalStrict(serialized, result)
				if err != nil {
					return nil, HardError{
						fmt.Errorf("LiteralLoader: %w", err),
					}
				}
				return result, nil
			}})
	}

	return self
}

func (self *Loader) WithEnvLoader(env_var string) *Loader {
	self = self.Copy()
	self.loaders = append(self.loaders, loaderFunction{
		name: "WithEnvLoader",
		loader_func: func(self *Loader) (*config_proto.Config, error) {
			env_config := os.Getenv(env_var)
			if env_config != "" {
				self.Log("Loading config from env %v (%v)", env_var, env_config)
				result, err := read_config_from_file(env_config)
				if err != nil {
					return result, HardError{
						fmt.Errorf("EnvLoader: %w", err),
					}
				}
				return result, nil
			}
			return nil, fmt.Errorf("Env var %v is not set", env_var)
		}})

	return self
}

func (self *Loader) WithEnvLiteralLoader(env_var string) *Loader {
	self = self.Copy()
	self.loaders = append(self.loaders, loaderFunction{
		name: "WithEnvLiteralLoader",
		loader_func: func(self *Loader) (*config_proto.Config, error) {
			env_config := os.Getenv(env_var)
			if env_config != "" {
				self.Log("Loading literal config from env %v", env_var)
				result := &config_proto.Config{}
				err := utils.YamlUnmarshalStrict([]byte(env_config), result)
				if err != nil {
					return nil, HardError{
						fmt.Errorf("EnvLiteralLoader: %w", err),
					}
				}
				return result, nil
			}
			return nil, fmt.Errorf("Env var %v is not set", env_var)
		}})

	return self
}

func (self *Loader) WithEmbedded(embedded_file string) *Loader {
	self = self.Copy()
	self.loaders = append(self.loaders, loaderFunction{
		name: "WithEmbedded",
		loader_func: func(self *Loader) (*config_proto.Config, error) {
			// Try to get the embedded config inside the binary.
			if embedded_file == "" {
				result, err := read_embedded_config()
				if err != nil {
					// not a critical error - the binary does not have
					// to have an embedded config
					return nil, silentError
				}

				self.Log("Loaded embedded config from binary")

				// Set the EmbeddedFile for the "me" accessor- we will
				// get binaries from this file.
				EmbeddedFile, err = os.Executable()
				return result, err
			}

			// Ensure the "me" accessor uses this file for embedded zip.
			full_path, err := filepath.Abs(embedded_file)
			if err != nil {
				return nil, err
			}

			EmbeddedFile = full_path

			result, err := ExtractEmbeddedConfig(full_path)
			if err == nil {
				self.Log("Loaded embedded config from %v", full_path)
				return result, nil
			}

			self.Log("Unable to parse embedded config from %v: %v", full_path, err.Error())
			return result, HardError{err}
		}})
	return self
}

func (self *Loader) WithApiLoader(filename string) *Loader {
	if filename == "" {
		return self
	}

	self = self.Copy()
	self.loaders = append(self.loaders, loaderFunction{
		name: "WithApiLoader",
		loader_func: func(self *Loader) (*config_proto.Config, error) {
			result, err := read_api_config_from_file(filename)
			if err != nil {
				// This is a hard error since the user specified an api
				// file but we could not load it.
				return result, HardError{
					fmt.Errorf("ApiLoader: %w", err),
				}
			}
			self.Log("Loaded api config from %v (User %v - %v)",
				filename,
				result.ApiConfig.Name,
				result.ApiConfig.ClientCertFingerprint)
			return result, nil
		}})
	return self
}

func (self *Loader) WithEnvApiLoader(env_var string) *Loader {
	self = self.Copy()
	self.loaders = append(self.loaders, loaderFunction{
		name: "WithEnvApiLoader",
		loader_func: func(self *Loader) (*config_proto.Config, error) {
			env_config := os.Getenv(env_var)
			if env_config != "" {
				self.Log("Loading config from env %v (%v)", env_var, env_config)
				result, err := read_api_config_from_file(env_config)
				if err != nil {
					return result, HardError{
						fmt.Errorf("EnvApiLoader: %w", err),
					}
				}
				self.Log("Loaded api config from %v (User %v - %v)",
					env_config,
					result.ApiConfig.Name,
					result.ApiConfig.ClientCertFingerprint)
				return result, nil
			}
			return nil, fmt.Errorf("Env var %v is not set", env_var)
		}})
	return self
}

func (self *Loader) Copy() *Loader {
	return &Loader{
		verbose:         self.verbose,
		use_writeback:   self.use_writeback,
		logger:          self.logger,
		loaders:         append([]loaderFunction{}, self.loaders...),
		validators:      append([]validatorFunction{}, self.validators...),
		config_mutators: append([]configMutator{}, self.config_mutators...),
		readonly:        self.readonly,
	}
}

func (self *Loader) Log(format string, v ...interface{}) {
	if self.readonly {
		return
	}

	if self.logger == nil {
		logging.Prelog(format, v...)
	} else {
		self.logger.Info(format, v...)
	}
}

func (self *Loader) Validate(config_obj *config_proto.Config) error {
	var err error

	if !self.readonly {
		logging.Reset()
		logging.SuppressLogging = !self.verbose
	}

	// Mark the config as verbose.
	config_obj.Verbose = self.verbose

	// Apply any configuration mutators
	for _, mutator := range self.config_mutators {
		debug("Trying mutator %v", mutator.name)
		err = mutator.config_mutator_func(config_obj)
		if err != nil {
			return err
		}
	}

	// Initialize the logging and dump early messages into the
	// correct log destination.
	if !self.readonly {
		if self.required_logging {
			err = logging.InitLogging(config_obj)
			if err != nil {
				return err
			}
		} else {
			// Logging is not required so if it fails we don't
			// care.
			_ = logging.InitLogging(config_obj)
		}
	}

	// Set the logger for the rest of the loading process.
	self.logger = logging.GetLogger(config_obj, &logging.ToolComponent)

	for _, validator := range self.validators {
		debug("Trying validator %v", validator.name)
		err = validator.validator(self, config_obj)
		if err != nil {
			self.Log("%v", err)
			return err
		}
	}

	if config_obj.Autoexec != nil {
		err = ValidateAutoexecConfig(config_obj)
		if err != nil {
			return err
		}
	}

	if config_obj.Frontend != nil {
		err = ValidateFrontendConfig(config_obj)
		if err != nil {
			return err
		}
	}

	if config_obj.Datastore != nil {
		err = ValidateDatastoreConfig(config_obj)
		if err != nil {
			return err
		}
	}

	if config_obj.Client != nil {
		// We only use the writeback for certain cases where is it
		// needed:
		// - Running as a client, pool client , service etc
		//
		// Other cases do not use the writeback and will fail to write
		// on it. This stops us randomly writing the writeback when
		// e.g. run as a command line tool, offline collector etc.
		//
		// The main programs will set this via WithWriteback()
		// directive when they prepare the config loader.
		if self.use_writeback && !self.readonly {
			writeback_service := writeback.GetWritebackService()

			// It is ok if writeback is not readable - we will create
			_ = writeback_service.LoadWriteback(config_obj)
		}
		err := ValidateClientConfig(config_obj)
		if err != nil {
			return err
		}
	}

	return nil
}

func (self *Loader) LoadAndValidate() (*config_proto.Config, error) {
	for _, loader := range self.loaders {
		debug("Trying loader %v", loader.name)
		result, err := loader.loader_func(self)
		if err == nil {
			return result, self.Validate(result)
		}

		// Stop on hard errors.
		he, ok := err.(HardError)
		if ok {
			return nil, he.Err
		}
		if err != silentError {
			self.Log("%v", err)
		}
	}
	return nil, errors.New("Unable to load config from any source.")
}

func read_config_from_file(filename string) (*config_proto.Config, error) {
	result := &config_proto.Config{}

	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, errors.Wrap(err, 0)
	}

	err = utils.YamlUnmarshalStrict(data, result)
	if err != nil {
		return nil, errors.Wrap(err, 0)
	}
	return result, nil
}

func read_api_config_from_file(filename string) (*config_proto.Config, error) {
	result := &config_proto.Config{ApiConfig: &config_proto.ApiClientConfig{}}

	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, errors.Wrap(err, 0)
	}

	err = utils.YamlUnmarshalStrict(data, result.ApiConfig)
	if err != nil {
		return nil, errors.Wrap(err, 0)
	}

	// Calculate the fingerprint
	cert, err := utils.ParseX509CertFromPemStr([]byte(result.ApiConfig.ClientCert))
	if err != nil {
		return nil, HardError{err}
	}
	result.ApiConfig.ClientCertFingerprint = fmt.Sprintf(
		"%x", sha256.Sum256(cert.Raw))

	// The name stored in the config file is not really relevant as we
	// always use the CN in the certificate. So we just overwrite it
	// with the correct name.
	result.ApiConfig.Name = cert.Subject.CommonName

	return result, nil
}

func debug(message string, args ...interface{}) {
	// logging.Prelog(message, args...)
}
