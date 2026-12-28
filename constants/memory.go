package constants

const (
	MAX_MEMORY_SMALL  = 1 * 1024 * 1024
	MAX_MEMORY_MEDIUM = 10 * 1024 * 1024
	MAX_MEMORY_LARGE  = 100 * 1024 * 1024
	MAX_MEMORY_HUGE   = 1000 * 1024 * 1024

	// The absolute max number of rows we accept in a single blob.
	MAX_ROW_LIMIT = 1000000

	// The GUI will truncate the env to this many chars
	MAX_ENV_TRUNCATE_LIMIT = 100

	// The default max size of datastore objects.
	MAX_DATASTORE_OBJECTS = 4 * 1024 * 1024

	// A reasonable size for IO transfers
	BLOCK_SIZE = 512 * 1024

	// Largest uploaded file that makes sense 1Tb.
	MAX_FILE_SIZE = 1024 * 1024 * 1024 * 1024

	// Maximum length of a reasonable filename in bytes. Filenames
	// long than this will be compressed in the filestore.
	MAX_FILENAME = 256
)
