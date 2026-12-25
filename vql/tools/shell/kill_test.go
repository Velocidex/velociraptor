package shell

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/Velocidex/ordereddict"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

func TestShellSessionControlKill(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	scope := vql_subsystem.MakeScope()
	scope.SetContext(vql_subsystem.ACL_MANAGER_VAR, acl_managers.NullACLManager{})
	defer scope.Close()

	// A long running command that does not read its stdin, so
	// closing stdin will not make it exit.
	argv := []string{"sleep", "60"}
	if runtime.GOOS == "windows" {
		argv = []string{"ping", "-n", "60", "127.0.0.1"}
	}

	name := "TestShellSessionControlKill"
	session, ok := (StartShellFunction{}).Call(ctx, scope,
		ordereddict.NewDict().
			Set("argv", argv).
			Set("name", name)).(*ShellSession)
	assert.True(t, ok)

	(&ShellSessionControl{}).Call(ctx, scope, ordereddict.NewDict().
		Set("name", name).
		Set("kill", true))

	// The session is removed from the manager.
	_, pres := shellManager.GetByName(name)
	assert.False(t, pres)

	// The output channel closes once the process is gone.
	deadline := time.After(20 * time.Second)
	for {
		select {
		case _, ok := <-session.output:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatalf("shell session was not killed")
		}
	}
}
