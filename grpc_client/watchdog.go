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
// Client stubs for GRPC connections.
package grpc_client

import (
	"context"
	"os"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
)

// WatchdogOptions tunes a WatchedAPIClient. A healthy backend
// answers pings in milliseconds so only a genuinely stuck connection
// will accumulate consecutive timeouts.
type WatchdogOptions struct {
	// How often to ping the backend, and how long to wait for it.
	Interval time.Duration
	Timeout  time.Duration

	// Consecutive ping timeouts before dialing a new connection.
	MaxFailures int

	// When the backend stays unresponsive we keep trying to dial a
	// fresh connection every cycle. Only if reconnecting keeps
	// failing for this many cycles do we give up and exit, letting
	// the client that started us (an editor, an AI client) restart
	// us.
	MaxReconnectFailures int
}

var DefaultWatchdogOptions = WatchdogOptions{
	Interval:             10 * time.Second,
	Timeout:              10 * time.Second,
	MaxFailures:          3,
	MaxReconnectFailures: 10,
}

// PingFunc makes one cheap call that any working backend answers.
type PingFunc func(ctx context.Context, client api_proto.APIClient) error

// WatchedAPIClient keeps a long lived API connection healthy for
// local proxies such as the LSP and MCP servers.
//
// When the Velociraptor frontend behind a proxy dies or restarts,
// the gRPC channel can silently black hole every call while looking
// perfectly alive at the transport level - from the proxy's client
// point of view requests are simply never answered. The watchdog
// pings the backend periodically and, once pings keep timing out,
// dials a fresh connection and swaps it in without dropping the
// proxy's own session.
//
// If dialing fresh connections keeps failing as well we exit so the
// client that started the proxy can restart it.
type WatchedAPIClient struct {
	// The api client is accessed from both the proxy's calls and
	// the watchdog goroutine which may swap it for a freshly dialed
	// connection - hence the atomic container.
	client atomic.Value // holds api_proto.APIClient

	ping  PingFunc
	debug func(format string, v ...interface{})
	opts  WatchdogOptions

	// Dials a new connection, and exits the process. Replaced in
	// tests.
	dial func(ctx context.Context) (api_proto.APIClient, error)
	exit func(code int)
}

// NewWatchedAPIClient wraps client and starts its watchdog, which
// runs until ctx is done. Connection parameters are needed to dial
// a fresh connection when the current one becomes unresponsive.
// debug may be nil.
func NewWatchedAPIClient(
	ctx context.Context,
	client api_proto.APIClient,
	identity CallerIdentity,
	config_obj *config_proto.Config,
	ping PingFunc,
	debug func(format string, v ...interface{})) *WatchedAPIClient {

	self := newWatchedAPIClient(client, ping, debug, DefaultWatchdogOptions)
	self.dial = func(ctx context.Context) (api_proto.APIClient, error) {
		// The pool never re-issues the connection we hold (its
		// closer is a no-op) so this always results in a freshly
		// dialed channel.
		new_client, _, err := Factory.GetAPIClient(ctx, identity, config_obj)
		return new_client, err
	}
	go self.watch(ctx)
	return self
}

func newWatchedAPIClient(client api_proto.APIClient, ping PingFunc,
	debug func(format string, v ...interface{}),
	opts WatchdogOptions) *WatchedAPIClient {
	if debug == nil {
		debug = func(format string, v ...interface{}) {}
	}
	self := &WatchedAPIClient{
		ping:  ping,
		debug: debug,
		opts:  opts,
		exit:  os.Exit,
	}
	self.client.Store(client)
	return self
}

// Get returns the current connection. Call it for every request
// rather than keeping the result, so a reconnect takes effect.
func (self *WatchedAPIClient) Get() api_proto.APIClient {
	return self.client.Load().(api_proto.APIClient)
}

type watchdogState struct {
	failures           int
	reconnect_failures int
}

func (self *WatchedAPIClient) watch(ctx context.Context) {
	state := &watchdogState{}
	ticker := time.NewTicker(self.opts.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			self.check(state)
		}
	}
}

// check runs one watchdog cycle.
func (self *WatchedAPIClient) check(state *watchdogState) {
	ping_ctx, cancel := context.WithTimeout(
		context.Background(), self.opts.Timeout)
	err := self.ping(ping_ctx, self.Get())
	cancel()

	// Only timeouts indicate a stuck connection - the transport
	// looks alive but nothing answers. Any other outcome (success,
	// fast refusal, connection down) either proves the backend is
	// responsive or is something gRPC retries on its own (e.g.
	// Unavailable while the frontend restarts), so those reset the
	// failure count.
	if err == nil || status.Code(err) != codes.DeadlineExceeded {
		if err != nil {
			self.debug("Watchdog: ping: %v", err)
		}
		state.failures = 0
		return
	}

	state.failures++
	self.debug("Watchdog: backend unresponsive (%v/%v)",
		state.failures, self.opts.MaxFailures)
	if state.failures < self.opts.MaxFailures {
		return
	}

	// The connection is stuck - dial a brand new one and swap it in.
	reconnect_ctx, reconnect_cancel := context.WithTimeout(
		context.Background(), self.opts.Timeout)
	new_client, err := self.dial(reconnect_ctx)
	reconnect_cancel()
	if err == nil {
		self.client.Store(new_client)
		self.debug("Watchdog: reconnected to backend")
		state.failures = 0
		state.reconnect_failures = 0
		return
	}

	// Reconnecting failed too - keep trying on future cycles until
	// we exceed our budget, then exit so our client can restart us.
	state.reconnect_failures++
	state.failures = 0
	self.debug("Watchdog: reconnect failed (%v/%v): %v",
		state.reconnect_failures, self.opts.MaxReconnectFailures, err)
	if state.reconnect_failures >= self.opts.MaxReconnectFailures {
		self.debug("Watchdog: giving up, exiting so the client can reconnect")
		self.exit(1)
	}
}
