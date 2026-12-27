package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/artifacts"
	"www.velocidex.com/golang/velociraptor/services/debug"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	vfilter "www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
	"www.velocidex.com/golang/vfilter/types"
)

var (
	shellManager = &ShellManager{
		sessions: map[string]*ShellSession{},
	}

	closeChannelMagic = fmt.Sprintf("%v", utils.GetGUID())
)

type ShellManager struct {
	mu       sync.Mutex
	sessions map[string]*ShellSession
}

func (self *ShellManager) Remove(name string) {
	self.mu.Lock()
	defer self.mu.Unlock()

	delete(self.sessions, name)
}

func (self *ShellManager) GetByName(name string) (*ShellSession, bool) {
	self.mu.Lock()
	defer self.mu.Unlock()

	res, pres := self.sessions[name]
	return res, pres
}

func (self *ShellManager) Get(
	ctx context.Context, scope vfilter.Scope,
	args *StartShellFunctionArgs) (*ShellSession, error) {
	self.mu.Lock()
	defer self.mu.Unlock()

	res, pres := self.sessions[args.Name]
	if pres {
		return res, nil
	}

	res, err := self.newShellSession(ctx, scope, args)
	if err != nil {
		return nil, err
	}

	self.sessions[args.Name] = res
	return res, err
}

func (self *ShellManager) mergeSecretToRequest(
	ctx context.Context, scope vfilter.Scope,
	arg *StartShellFunctionArgs) (*StartShellFunctionArgs, error) {
	execve_args := &ShellPluginArgs{
		Argv:   arg.Argv,
		Env:    arg.Env,
		Cwd:    arg.Cwd,
		Secret: arg.Secret}

	res, err := mergeSecretToRequest(ctx, scope, execve_args, arg.Secret)
	if err != nil {
		return nil, err
	}

	return &StartShellFunctionArgs{
		Argv: res.Argv,
		Env:  res.Env,
		Cwd:  res.Cwd,
	}, nil
}

func (self *ShellManager) newShellSession(
	ctx context.Context, scope vfilter.Scope,
	arg *StartShellFunctionArgs) (res *ShellSession, err error) {

	if len(arg.Argv) == 0 {
		return nil, errors.New("Argv not provided")
	}

	original_args := append([]string{}, arg.Argv...)
	if arg.Secret != "" {
		arg, err = self.mergeSecretToRequest(ctx, scope, arg)
		if err != nil {
			return nil, err
		}
	}

	output_chan := make(chan types.Row)
	wg := &sync.WaitGroup{}

	sub_ctx, cancel := context.WithCancel(ctx)
	err = scope.AddDestructor(cancel)
	if err != nil {
		cancel()
		return
	}

	scope.Log("shell_session: Running external command %v", original_args)
	command := exec.CommandContext(sub_ctx, arg.Argv[0], arg.Argv[1:]...)
	if arg.Env != nil {
		for _, i := range arg.Env.Items() {
			command.Env = append(command.Env,
				fmt.Sprintf("%s=%s", i.Key, i.Value))
		}
	}
	command.Dir = arg.Cwd
	command.WaitDelay = time.Second
	command.Cancel = func() error {
		cancel()
		return nil
	}
	UpdateCommandForOS(command)

	stdin_pipe, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}

	// Own the read ends so command.Wait can reap the shell without
	// closing pipes that still have output buffered in them.
	stdout_pipe, stdout_writer, err := os.Pipe()
	if err != nil {
		stdin_pipe.Close()
		return nil, err
	}
	defer stdout_writer.Close()
	command.Stdout = stdout_writer

	stderr_pipe, stderr_writer, err := os.Pipe()
	if err != nil {
		stdin_pipe.Close()
		stdout_pipe.Close()
		return nil, err
	}
	defer stderr_writer.Close()
	command.Stderr = stderr_writer

	closeOutput := func() {
		stdout_pipe.Close()
		stderr_pipe.Close()
	}

	input_chan := make(chan string, 10)

	res = &ShellSession{
		Name:    arg.Name,
		wg:      wg,
		owner:   self,
		cancel:  cancel,
		input:   input_chan,
		output:  output_chan,
		command: command,
		stdin:   stdin_pipe,
		stdout:  stdout_pipe,
		stderr:  stderr_pipe,

		Started: utils.GetTime().Now(),
	}

	err = vql_subsystem.GetRootScope(scope).AddDestructor(res.Close)
	if err != nil {
		stdin_pipe.Close()
		closeOutput()
		return nil, err
	}

	err = command.Start()
	if err != nil {
		closeOutput()
		return nil, err
	}

	readers := &sync.WaitGroup{}
	readers.Add(2)
	go pumpFromPipeToOutput(sub_ctx, readers, stdout_pipe, func(data []byte) {
		res.updateStat(func(in *ShellSession) {
			in.TotalBytesStdout += len(data)
		})

		select {
		case <-sub_ctx.Done():
			return
		case output_chan <- &ShellResult{
			Stdout: string(data),
		}:
		}
	})

	go pumpFromPipeToOutput(sub_ctx, readers, stderr_pipe, func(data []byte) {
		res.updateStat(func(in *ShellSession) {
			in.TotalBytesStderr += len(data)
		})

		select {
		case <-sub_ctx.Done():
			return
		case output_chan <- &ShellResult{
			Stderr: string(data),
		}:
		}
	})

	// Also report any stdin messages to the output channel. This
	// ensures they are delivered in order.
	wg.Add(1)
	go pumpToPipeFromInput(sub_ctx, wg, input_chan, func(data string) {
		if data == closeChannelMagic {
			res.Close()
			return
		}

		res.updateStat(func(in *ShellSession) {
			in.TotalBytesStdin += len(data)
			in.LastCommand = string(data)
		})

		select {
		case <-sub_ctx.Done():
			return
		case output_chan <- &ShellResult{
			Stdin: data,
		}:
			_, _ = stdin_pipe.Write([]byte(data))
		}
	})

	go func() {
		// A child may inherit the pipes and keep them open after the
		// shell exits. Use the command's normal drain limit in that case.
		stop := context.AfterFunc(sub_ctx, closeOutput)
		err := command.Wait()
		if err != nil {
			scope.Log("shell_session: command exited with %v", err)
		}

		timer := time.AfterFunc(command.WaitDelay, closeOutput)
		readers.Wait()
		if !timer.Stop() && sub_ctx.Err() == nil {
			scope.Log("shell_session: timed out draining command output")
		}
		stop()
		closeOutput()
		cancel()
		wg.Wait()
		close(res.output)
	}()

	return res, nil
}

func (self *ShellManager) WriteProfile(ctx context.Context,
	scope vfilter.Scope, output_chan chan vfilter.Row) {
	self.mu.Lock()
	defer self.mu.Unlock()

	for _, v := range self.sessions {
		v.WriteProfile(ctx, scope, output_chan)
	}
}

// A shell is a persistent session
type ShellSession struct {
	mu sync.Mutex

	wg         *sync.WaitGroup
	cancel     func()
	_IsRunning bool
	Name       string
	owner      *ShellManager

	// Shell output will be pushed to this channel. SELECTing from
	// ShellSession will read from this channel.
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	stderr  io.ReadCloser
	command *exec.Cmd
	closed  bool

	// Stats
	TotalBytesStdin  int
	TotalBytesStdout int
	TotalBytesStderr int
	LastCommand      string
	Started          time.Time

	input  chan string
	output chan vfilter.Row
}

func (self *ShellSession) updateStat(cb func(in *ShellSession)) {
	self.mu.Lock()
	defer self.mu.Unlock()

	cb(self)
}

func (self *ShellSession) WriteProfile(ctx context.Context,
	scope vfilter.Scope, output_chan chan vfilter.Row) {
	self.mu.Lock()
	defer self.mu.Unlock()

	select {
	case <-ctx.Done():
		return
	case output_chan <- ordereddict.NewDict().
		Set("Name", self.Name).
		Set("StartedAgo", utils.GetTime().Now().
			Sub(self.Started).Round(time.Second).String()).
		Set("LastCommand", self.LastCommand).
		Set("TotalBytesStdin", self.TotalBytesStdin).
		Set("TotalBytesStdout", self.TotalBytesStdout).
		Set("TotalBytesStderr", self.TotalBytesStderr):
	}
}

func (self *ShellSession) WriteStdin(ctx context.Context, data string) {
	self.mu.Lock()
	closed := self.closed
	self.mu.Unlock()

	if closed {
		return
	}

	select {
	case <-ctx.Done():
		return
	case self.input <- data:
	}
}

func (self *ShellSession) CloseStdin() {
	self.input <- closeChannelMagic
}

// Kill terminates the session's process immediately and closes the
// session. Unlike CloseStdin() this does not rely on the process
// exiting by itself.
func (self *ShellSession) Kill() {
	if self.command.Process != nil {
		_ = self.command.Process.Kill()
	}

	// Cancelling the context also stops the pumping goroutines.
	self.cancel()
	self.Close()
}

type StartShellFunctionArgs struct {
	Argv   []string          `vfilter:"required,field=argv,doc=Argv to run the command with."`
	Env    *ordereddict.Dict `vfilter:"optional,field=env,doc=Environment variables to launch with."`
	Cwd    string            `vfilter:"optional,field=cwd,doc=If specified we change to this working directory first."`
	Secret string            `vfilter:"optional,field=secret,doc=The name of a secret to use."`
	Name   string            `vfilter:"optional,field=name,doc=The name of the shell session. If the session already exists, we just return a handle to it."`
}

type StartShellFunction struct{}

func (self StartShellFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	err := vql_subsystem.CheckAccess(scope, acls.EXECVE)
	if err != nil {
		scope.Log("shell_session: %v", err)
		return vfilter.Null{}
	}

	// Check the config if we are allowed to execve at all.
	config_obj, ok := artifacts.GetConfig(scope)
	if ok && config_obj.PreventExecve {
		scope.Log("shell_session: Not allowed to execve by configuration.")
		return vfilter.Null{}
	}

	arg := &StartShellFunctionArgs{}
	err = arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Error("shell_session: %v", err)
		return vfilter.Null{}
	}

	res, err := shellManager.Get(ctx, scope, arg)
	if err != nil {
		scope.Error("shell_session: %v", err)
		return vfilter.Null{}
	}

	return res
}

func (self StartShellFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "shell_session",
		Doc:      "Recreate or retrieve a shell session handle.",
		ArgType:  type_map.AddType(scope, &StartShellFunctionArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Permissions(acls.EXECVE).Build(),
		Version:  1,
	}
}

func init() {
	vql_subsystem.RegisterFunction(&StartShellFunction{})
	debug.RegisterProfileWriter(debug.ProfileWriterInfo{
		Name:          "shell_sessions",
		Description:   "Current state of the Shell sessions",
		ProfileWriter: shellManager.WriteProfile,
		Categories:    []string{"Global", "VQL", "Plugins"},
	})
}
