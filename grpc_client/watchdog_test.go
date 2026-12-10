package grpc_client

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
)

// fakeClient is a distinct APIClient value; only its identity matters.
type fakeClient struct {
	api_proto.APIClient
	name string
}

func newTestWatchdog(ping_err *error, dial_err *error) (
	*WatchedAPIClient, *int, *int) {
	dials, exits := 0, 0
	self := newWatchedAPIClient(&fakeClient{name: "first"},
		func(ctx context.Context, c api_proto.APIClient) error { return *ping_err },
		nil, DefaultWatchdogOptions)
	self.dial = func(ctx context.Context) (api_proto.APIClient, error) {
		dials++
		if *dial_err != nil {
			return nil, *dial_err
		}
		return &fakeClient{name: "second"}, nil
	}
	self.exit = func(code int) { exits++ }
	return self, &dials, &exits
}

func TestWatchdogKeepsAHealthyConnection(t *testing.T) {
	var ping_err, dial_err error
	self, dials, _ := newTestWatchdog(&ping_err, &dial_err)
	state := &watchdogState{}

	for i := 0; i < 10; i++ {
		self.check(state)
	}
	// A fast refusal proves the backend answers too.
	ping_err = status.Error(codes.PermissionDenied, "no")
	self.check(state)

	assert.Equal(t, 0, *dials)
	assert.Equal(t, "first", self.Get().(*fakeClient).name)
}

func TestWatchdogReconnectsAfterRepeatedTimeouts(t *testing.T) {
	ping_err := status.Error(codes.DeadlineExceeded, "stuck")
	var dial_err error
	self, dials, _ := newTestWatchdog(&ping_err, &dial_err)
	state := &watchdogState{}

	for i := 0; i < DefaultWatchdogOptions.MaxFailures-1; i++ {
		self.check(state)
	}
	assert.Equal(t, 0, *dials, "reconnected too early")

	self.check(state)
	assert.Equal(t, 1, *dials)
	assert.Equal(t, "second", self.Get().(*fakeClient).name)
	assert.Equal(t, 0, state.failures)
}

func TestWatchdogExitsWhenReconnectKeepsFailing(t *testing.T) {
	ping_err := status.Error(codes.DeadlineExceeded, "stuck")
	dial_err := errors.New("connection refused")
	self, _, exits := newTestWatchdog(&ping_err, &dial_err)
	state := &watchdogState{}

	cycles := DefaultWatchdogOptions.MaxFailures *
		DefaultWatchdogOptions.MaxReconnectFailures
	for i := 0; i < cycles-1; i++ {
		self.check(state)
	}
	assert.Equal(t, 0, *exits, "gave up too early")

	self.check(state)
	assert.Equal(t, 1, *exits)
	assert.Equal(t, "first", self.Get().(*fakeClient).name)
}
