package api

/*

# How paths are handled in Velociraptor.

Velociraptor treats paths as a list of components. Each component is a
string which may contain arbitrary bytes - including path separators.

Ultimately these paths need to be encoded into a filesystem backend
which has many rules about the types of characters allowed on them. We
therefore need to apply conversions to make the general path fit in
the filesystem backend restrictions - this process is called
Sanitization.

For example consider a path like: ["a", "b/c"]

The path consists of two components, one of which happens to have a
path separator. Therefore in order to store it on the filesystem we
must sanitize the components and come up with a filesystem path like
this: "/a/b%2Ec/"

Velociraptor paths can come from many different sources but all
internal representations consist of a list of components. For example:

Client path -> paths.DatastorePathFromClientPath() -> DatastorePath()
path managers -> DatastorePath()
*/

type PathType int

const (
	// By default prefer to store datastore items as JSON but some
	// items may still be protobuf when performance is needed.
	PATH_TYPE_DATASTORE_JSON PathType = iota
	PATH_TYPE_DATASTORE_PROTO
	PATH_TYPE_DATASTORE_DIRECTORY
	PATH_TYPE_DATASTORE_UNKNOWN

	PATH_TYPE_FILESTORE_JSON
	PATH_TYPE_FILESTORE_JSON_INDEX
	PATH_TYPE_FILESTORE_JSON_TIME_INDEX

	// Used to write sparse indexes
	PATH_TYPE_FILESTORE_SPARSE_IDX

	// Used to write zip files in the download folder.
	PATH_TYPE_FILESTORE_DOWNLOAD_ZIP
	PATH_TYPE_FILESTORE_DOWNLOAD_REPORT

	// Used to write chunk files
	PATH_TYPE_FILESTORE_CHUNK_INDEX

	// TMP files
	PATH_TYPE_FILESTORE_TMP
	PATH_TYPE_FILESTORE_CSV

	// Used for artifacts
	PATH_TYPE_FILESTORE_YAML

	// Used to read raw db paths with the file store.  FIXME: This
	// only works when data store and file store share path - this is
	// currently only needed to read data store items with the fs
	// accessor.
	PATH_TYPE_FILESTORE_DB
	PATH_TYPE_FILESTORE_DB_JSON

	PATH_TYPE_FILESTORE_DIRECTORY

	// Arbitrary extensions.
	PATH_TYPE_FILESTORE_ANY
)

func (self PathType) IsDatastoreType() bool {
	return self <= PATH_TYPE_DATASTORE_UNKNOWN
}

func (self PathType) String() string {
	switch self {
	case PATH_TYPE_DATASTORE_JSON:
		return "PATH_TYPE_DATASTORE_JSON"

	case PATH_TYPE_DATASTORE_PROTO:
		return "PATH_TYPE_DATASTORE_PROTO"

	case PATH_TYPE_DATASTORE_DIRECTORY:
		return "PATH_TYPE_DATASTORE_DIRECTORY"

	case PATH_TYPE_DATASTORE_UNKNOWN:
		return "PATH_TYPE_DATASTORE_UNKNOWN"

	case PATH_TYPE_FILESTORE_JSON:
		return "PATH_TYPE_FILESTORE_JSON"

	case PATH_TYPE_FILESTORE_JSON_INDEX:
		return "PATH_TYPE_FILESTORE_JSON_INDEX"

	case PATH_TYPE_FILESTORE_JSON_TIME_INDEX:
		return "PATH_TYPE_FILESTORE_JSON_TIME_INDEX"

	case PATH_TYPE_FILESTORE_SPARSE_IDX:
		return "PATH_TYPE_FILESTORE_SPARSE_IDX"

	case PATH_TYPE_FILESTORE_DOWNLOAD_ZIP:
		return "PATH_TYPE_FILESTORE_DOWNLOAD_ZIP"

	case PATH_TYPE_FILESTORE_CHUNK_INDEX:
		return "PATH_TYPE_FILESTORE_CHUNK_INDEX"

	case PATH_TYPE_FILESTORE_DOWNLOAD_REPORT:
		return "PATH_TYPE_FILESTORE_DOWNLOAD_REPORT"

	case PATH_TYPE_FILESTORE_TMP:
		return "PATH_TYPE_FILESTORE_TMP"
	case PATH_TYPE_FILESTORE_CSV:
		return "PATH_TYPE_FILESTORE_CSV"

	case PATH_TYPE_FILESTORE_YAML:
		return "PATH_TYPE_FILESTORE_YAML"

	case PATH_TYPE_FILESTORE_DB:
		return "PATH_TYPE_FILESTORE_DB"

	case PATH_TYPE_FILESTORE_DB_JSON:
		return "PATH_TYPE_FILESTORE_DB_JSON"

	case PATH_TYPE_FILESTORE_DIRECTORY:
		return "PATH_TYPE_FILESTORE_DIRECTORY"

	case PATH_TYPE_FILESTORE_ANY:
		return "PATH_TYPE_FILESTORE_ANY"
	default:
		return "Unknown PATH_TYPE"
	}
}

type _PathSpec interface {
	// A path suitable to be exchanged with the client.
	AsClientPath() string

	Components() []string
	Base() string
	Type() PathType

	String() string
}

type DSPathSpec interface {
	_PathSpec

	Dir() DSPathSpec

	SetType(t PathType) DSPathSpec

	// Adds child components producing a new DSPathSpec
	AddChild(child ...string) DSPathSpec

	AsFilestorePath() FSPathSpec

	Tag() string
	SetTag(string) DSPathSpec

	// If true we can apply this path to ListChildren()
	IsDir() bool
	SetDir() DSPathSpec
}

type FSPathSpec interface {
	_PathSpec

	Dir() FSPathSpec

	SetType(t PathType) FSPathSpec

	AsDatastorePath() DSPathSpec

	Tag() string
	SetTag(string) FSPathSpec

	// Adds child components producing a new FSPathSpec. Maintains the
	// tag and type of the parent.
	AddChild(child ...string) FSPathSpec
}
