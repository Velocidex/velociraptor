/*
Velociraptor - Dig Deeper
Copyright (C) 2019-2025 Rapid7 Inc.

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published
by the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/

package mcp

import (
	"encoding/json"
	"fmt"

	"github.com/Velocidex/ordereddict"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// vql is the caller for the org this connection is in.
func (self *Server) vql() VQLCaller {
	return self.backend("")
}

// args starts a call's arguments.
func args() *ordereddict.Dict {
	return ordereddict.NewDict()
}

// decodeProto fills msg from a row or a function's result. Plugins
// and functions that return a proto give it as a dict of the field
// names of the proto (json.ConvertProtoToOrderedDict), or as its
// JSON form: the proto JSON decoder reads either.
func decodeProto(value any, msg proto.Message) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(data, msg)
}

// decodeRows decodes every row into a new T.
func decodeRows[T proto.Message](rows []*ordereddict.Dict, newT func() T) ([]T, error) {
	result := make([]T, 0, len(rows))
	for _, row := range rows {
		item := newT()
		if err := decodeProto(row, item); err != nil {
			return nil, fmt.Errorf("can't read a row: %w", err)
		}
		result = append(result, item)
	}
	return result, nil
}

// pageOf cuts rows read with one more than limit asked for to the
// page, and says if more follow.
func pageOf[T any](rows []T, limit int) ([]T, bool) {
	if len(rows) > limit {
		return rows[:limit], true
	}
	return rows, false
}

// rowMaps turns rows into maps for a reply, and lists their columns
// in the order they first appear.
func rowMaps(rows []*ordereddict.Dict) ([]string, []map[string]any) {
	columns := []string{}
	seen := map[string]bool{}
	result := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		item := make(map[string]any, row.Len())
		for _, k := range row.Keys() {
			v, _ := row.Get(k)
			item[k] = v
			if !seen[k] {
				seen[k] = true
				columns = append(columns, k)
			}
		}
		result = append(result, item)
	}
	return columns, result
}

// known is a count for a reply that may not know it.
func known(n int) *int64 {
	v := int64(n)
	return &v
}

// decodeJSON fills v (a Go value, not a proto) from a function's
// result.
func decodeJSON(value any, v any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}
