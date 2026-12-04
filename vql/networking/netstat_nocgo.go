//go:build (darwin || freebsd) && !cgo
// +build darwin freebsd
// +build !cgo

package networking

import (
	"context"

	"github.com/Velocidex/ordereddict"
	vfilter "www.velocidex.com/golang/vfilter"
)

// The darwin and freebsd netstat implementations need cgo. Builds
// without cgo still register the plugin, but it returns no rows.
func (self _NetstatPlugin) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) <-chan vfilter.Row {
	output_chan := make(chan vfilter.Row)
	close(output_chan)

	scope.Log("netstat: not supported in builds without cgo on this platform")
	return output_chan
}
