package parsers_test

import (
	"encoding/binary"
	"encoding/hex"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/Velocidex/ordereddict"
	"github.com/golang/snappy"
	"github.com/stretchr/testify/require"
	"www.velocidex.com/golang/velociraptor/vql/parsers"
	"www.velocidex.com/golang/vfilter/types"
)

func evalIDBVQLRows(t *testing.T, query string) []*ordereddict.Dict {
	t.Helper()
	scope := makeReadOnlyTestScope(nil)
	defer scope.Close()
	return evalVQLRows(t, scope, query)
}

func TestParseIDBKeyFunction(t *testing.T) {
	scope := makeReadOnlyTestScope(nil)
	defer scope.Close()

	info := parsers.ParseIDBKeyFunction{}.Info(scope, types.NewTypeMap())
	require.Equal(t, "parse_idb_key", info.Name)
	require.Equal(t, 1, info.Version)

	cases := []struct {
		name     string
		query    string
		wantKind string
		wantVal  any
	}{
		{
			name: "schema_v5_store_name_utf16be",
			query: `SELECT parse_idb_key(
				key=unhex(string="00010000320200"),
				value=unhex(string="007600610075006c0074")) AS R FROM scope()`,
			wantKind: "DatabaseMetadata",
			wantVal:  "vault",
		},
		{
			name: "snappy_ssv_json_dot_lookup",
			query: func() string {
				var ssv []byte
				ssv = append(ssv, 0xFF, 0x15, 0xFE)
				var tr [12]byte
				ssv = append(ssv, tr[:]...)
				ssv = append(ssv, 0xFF, 0x0F, 'o', '"', 4, 'r', 'o', 'l', 'e')
				ssv = append(ssv, '"', 5, 'a', 'd', 'm', 'i', 'n', '{', 1)
				val := append([]byte{0x07, 0xFF, 0x11, 0x02}, snappy.Encode(nil, ssv)...)
				key := []byte{0x00, 0x01, 0x02, 0x01, 0x01, 0x02, 0x00, 'u', 0x00, '1'}
				kExpr := `unhex(string="` + hex.EncodeToString(key) + `")`
				vExpr := `unhex(string="` + hex.EncodeToString(val) + `")`
				return `SELECT parse_idb_key(key=` + kExpr + `, value=` + vExpr + `).DecodedValue.role AS Val, ` +
					`parse_idb_key(key=` + kExpr + `).Kind AS Kind FROM scope()`
			}(),
			wantKind: "ObjectStoreData",
			wantVal:  "admin",
		},
		{
			name:     "malformed_returns_null",
			query:    `SELECT parse_idb_key(key=unhex(string="00")) AS R FROM scope()`,
			wantKind: "",
			wantVal:  nil,
		},
		{
			name: "ecma_large_number_key_and_js_error",
			query: `SELECT parse_idb_key(
				key=unhex(string="000101010300b07f062d407942"),
				value=unhex(string="01ff15fe000000000000000000000000ff1072546d220473796e632e")
			).DecodedValue.name + ":" + parse_idb_key(
				key=unhex(string="000101010300b07f062d407942")
			).UserKey AS Val,
			parse_idb_key(key=unhex(string="000101010300b07f062d407942")).Kind AS Kind FROM scope()`,
			wantKind: "ObjectStoreData",
			wantVal:  "TypeError:1735214000123",
		},
		{
			name:     "empty_returns_null",
			query:    `SELECT parse_idb_key(key="") AS R FROM scope()`,
			wantKind: "",
			wantVal:  nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rows := evalIDBVQLRows(t, tc.query)
			require.Len(t, rows, 1)
			if tc.wantKind == "" {
				v, _ := rows[0].Get("R")
				require.True(t, types.IsNil(v))
				return
			}
			if dRaw, ok := rows[0].Get("R"); ok {
				d := dRaw.(*ordereddict.Dict)
				k, _ := d.GetString("Kind")
				require.Equal(t, tc.wantKind, k)
				got, _ := d.Get("DecodedValue")
				require.Equal(t, tc.wantVal, got)
				return
			}
			k, _ := rows[0].GetString("Kind")
			require.Equal(t, tc.wantKind, k)
			got, _ := rows[0].Get("Val")
			require.Equal(t, tc.wantVal, got)
		})
	}
}

func TestLevelDBWithIDBCmp1StoreReconciliation(t *testing.T) {
	dir := t.TempDir()

	var negBuf, posBuf [9]byte
	negBuf[0], posBuf[0] = 0x03, 0x03
	binary.LittleEndian.PutUint64(negBuf[1:], math.Float64bits(math.Copysign(0, -1)))
	binary.LittleEndian.PutUint64(posBuf[1:], math.Float64bits(0.0))
	kNeg := append([]byte{0x00, 0x01, 0x01, 0x01}, negBuf[:]...)
	kPos := append([]byte{0x00, 0x01, 0x01, 0x01}, posBuf[:]...)

	var ve []byte
	ve = appendVarintU64(ve, 1) // Comparator tag
	ve = appendVarintBytes(ve, []byte("idb_cmp1"))
	ve = appendVarintU64(ve, 2) // LogNumber
	ve = appendVarintU64(ve, 3)
	ve = appendVarintU64(ve, 3) // NextFileNumber
	ve = appendVarintU64(ve, 4)
	ve = appendVarintU64(ve, 4) // LastSequence
	ve = appendVarintU64(ve, 20)

	var ssvOld, ssvNew []byte
	ssvOld = append(ssvOld, 0x01, 0xFF, 0x14, 0xFF, 0x0F, '"', 3, 'o', 'l', 'd')
	ssvNew = append(ssvNew, 0x02, 0xFF, 0x14, 0xFF, 0x0F, '"', 3, 'n', 'e', 'w')

	wal := buildLevelDBWALFrame(1, buildLevelDBWriteBatch(10, []testBatchOp{
		{key: kNeg, val: ssvOld},
		{key: kPos, val: ssvNew},
	}))

	require.NoError(t, os.WriteFile(filepath.Join(dir, "CURRENT"), []byte("MANIFEST-000001\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "MANIFEST-000001"), buildLevelDBWALFrame(1, ve), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "000003.log"), wal, 0o600))

	q := `SELECT Status, parse_idb_key(key=Key, value=Value) AS IDB ` +
		`FROM leveldb(file="` + filepath.ToSlash(dir) + `", active_only=TRUE)`
	rows := evalIDBVQLRows(t, q)
	require.Len(t, rows, 1)

	st, _ := rows[0].GetString("Status")
	require.Equal(t, "Live", st)
	idbRaw, _ := rows[0].Get("IDB")
	idb := idbRaw.(*ordereddict.Dict)
	uk, _ := idb.GetString("UserKey")
	require.Equal(t, "0", uk)
	dv, _ := idb.GetString("DecodedValue")
	require.Equal(t, "new", dv)
}
