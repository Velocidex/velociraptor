package parsers

import (
	"context"
	"sort"

	leveldb_parser "github.com/Velocidex/go-leveldb/parser"
	"github.com/Velocidex/ordereddict"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
)

const maxOrderedVQLDepth = 64

type ParseIDBKeyArgs struct {
	Key   string `vfilter:"required,field=key,doc=Raw Chromium IndexedDB (idb_cmp1) LevelDB key bytes."`
	Value string `vfilter:"optional,field=value,doc=Optional raw IndexedDB record value bytes to decode."`
}

type ParseIDBKeyFunction struct{}

func (self ParseIDBKeyFunction) Info(
	scope vfilter.Scope,
	type_map *vfilter.TypeMap,
) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name: "parse_idb_key",
		Doc: "Decode a Chromium IndexedDB (idb_cmp1) LevelDB key and optional " +
			"record value payload.",
		ArgType:  type_map.AddType(scope, &ParseIDBKeyArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Build(),
		Version:  1,
	}
}

func (self ParseIDBKeyFunction) Call(
	ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict,
) vfilter.Any {
	defer vql_subsystem.RegisterMonitor(ctx, "parse_idb_key", args)()

	arg := &ParseIDBKeyArgs{}
	if err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg); err != nil {
		scope.Log("ERROR:parse_idb_key: %v", err)
		return &vfilter.Null{}
	}
	if len(arg.Key) == 0 {
		return &vfilter.Null{}
	}

	info, ok := leveldb_parser.DecodeIDBKey([]byte(arg.Key))
	if !ok {
		return &vfilter.Null{}
	}

	var seqNum any
	if info.SequenceNumber >= 0 {
		seqNum = info.SequenceNumber
	}

	var recVer, wrapMode, decVal, extBlobs any
	if len(arg.Value) > 0 {
		if vi := leveldb_parser.DecodeIDBValue(info, []byte(arg.Value)); vi != nil {
			if vi.HasVersion {
				recVer = vi.RecordVersion
			}
			wrapMode = vi.WrapperMode
			decVal = toOrderedVQLValue(vi.Value, 0)
			if len(vi.ExternalBlobs) > 0 {
				extBlobs = toOrderedVQLBlobs(vi.ExternalBlobs)
			}
		}
	}

	return ordereddict.NewDict().
		Set("Kind", info.Kind).
		Set("SubType", info.SubType).
		Set("DatabaseID", info.DatabaseID).
		Set("ObjectStoreID", info.ObjectStoreID).
		Set("IndexID", info.IndexID).
		Set("Origin", info.Origin).
		Set("DatabaseName", info.DatabaseName).
		Set("ObjectStoreName", info.ObjectStoreName).
		Set("IndexName", info.IndexName).
		Set("UserKey", info.UserKey).
		Set("UserKeyType", info.UserKeyType).
		Set("PrimaryKey", info.PrimaryKey).
		Set("PrimaryKeyType", info.PrimaryKeyType).
		Set("SequenceNumber", seqNum).
		Set("RecordVersion", recVer).
		Set("WrapperMode", wrapMode).
		Set("DecodedValue", decVal).
		Set("ExternalBlobs", extBlobs)
}

func toOrderedVQLBlobs(
	blobs []leveldb_parser.IDBExternalObject,
) []*ordereddict.Dict {
	out := make([]*ordereddict.Dict, len(blobs))
	for i, b := range blobs {
		out[i] = ordereddict.NewDict().
			Set("Kind", b.Kind).
			Set("BlobNumber", b.BlobNumber).
			Set("MimeType", b.MimeType).
			Set("Size", b.Size).
			Set("FileName", b.FileName).
			Set("LastModifiedUTC", b.LastModifiedUTC).
			Set("RelativeBlobPath", b.RelativeBlobPath)
	}
	return out
}

func toOrderedVQLValue(v any, depth int) any {
	if v == nil {
		return nil
	}
	if depth > maxOrderedVQLDepth {
		return "<max_depth>"
	}
	switch val := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		d := ordereddict.NewDict()
		for _, k := range keys {
			d.Set(k, toOrderedVQLValue(val[k], depth+1))
		}
		return d
	case []any:
		out := make([]any, len(val))
		for i := range val {
			out[i] = toOrderedVQLValue(val[i], depth+1)
		}
		return out
	case []map[string]any:
		out := make([]any, len(val))
		for i := range val {
			out[i] = toOrderedVQLValue(val[i], depth+1)
		}
		return out
	case []leveldb_parser.IDBExternalObject:
		return toOrderedVQLBlobs(val)
	default:
		return v
	}
}

func init() {
	vql_subsystem.RegisterFunction(&ParseIDBKeyFunction{})
}
