// Package extension binds configured executables to the existing passive
// application observer feed. It implements a Ky protocol, not MCP.
package extension

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"sort"
	"time"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/config"
)

const protocol = "ky-extension-v1"

// Plugins starts no processes. Each enabled registration gets an independent
// observer worker, including negotiation, so startup cannot delay the frontend
// or compiled observers. Disabled registrations acquire nothing.
func Plugins(entries map[string]config.ExtensionConfig) []application.Plugin {
	return New(entries, nil).Plugins
}

func plugins(entries map[string]config.ExtensionConfig, bindings map[string]*binding) []application.Plugin {
	names := make([]string, 0, len(entries))
	for name, entry := range entries {
		if entry.Enabled {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var plugins []application.Plugin
	for _, name := range names {
		entry := entries[name]
		binding := bindings[name]
		plugins = append(plugins, application.Plugin{
			Name: "extension:" + name,
			Start: func(_ context.Context, execution application.Execution) (application.Observer, error) {
				return application.Observer{Run: func(ctx context.Context, feed application.Feed) error {
					return observe(ctx, execution, entry, feed, binding)
				}}, nil
			},
		})
	}
	return plugins
}

func observe(parent context.Context, execution application.Execution, entry config.ExtensionConfig, feed application.Feed, binding *binding) (result error) {
	if binding != nil {
		defer close(binding.done)
	}
	report := func(attached bool, reason string) {
		if execution.ReportStatus != nil {
			execution.ReportStatus(application.IntegrationStatus{Attached: attached, ReasonCode: reason})
		}
	}
	report(false, "connecting")
	defer func() {
		if parent.Err() != nil {
			result = parent.Err()
		}
		reason := "detached"
		if result != nil && parent.Err() == nil {
			reason = "observation_unavailable"
		}
		report(false, reason)
	}()
	interceptors := []string{}
	if binding != nil {
		interceptors = append(interceptors, "input.transform")
	}
	subscriptions := entry.Hooks.Subscriptions
	if !slices.Contains(subscriptions, "execution.state") && binding == nil {
		return errors.New("execution.state or input.transform is required")
	}
	connection := entry.Connection
	if connection == nil || connection.Transport != "stdio" {
		return errors.New("a stdio connection is required")
	}
	env := os.Environ()
	for key, mapping := range connection.Env {
		var value string
		switch {
		case mapping.Value != nil && mapping.FromEnv == nil:
			value = *mapping.Value
		case mapping.FromEnv != nil && mapping.Value == nil:
			var ok bool
			value, ok = os.LookupEnv(*mapping.FromEnv)
			if !ok {
				return errors.New("required environment reference is not set")
			}
		default:
			return errors.New("environment mappings require exactly one of value or from_env")
		}
		env = append(env, key+"="+value)
	}
	command := exec.Command(connection.Command, connection.Args...)
	command.Dir, command.Env = execution.Directory, env
	child, err := start(command)
	if err != nil {
		return errors.New("could not start executable (check command, permissions and environment)")
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	// Closing our pipe ends interrupts even a blocked OS write when a launcher
	// descendant retains stdin. Never rely on cooperative protocol cancellation.
	stopClose := context.AfterFunc(ctx, child.closePipes)
	defer stopClose()
	ready := make(chan bool, 1)
	detached := make(chan bool, 1)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer cancel()
		graceful := false
		defer func() { detached <- graceful }()
		scanner := bufio.NewScanner(child.stdout)
		// This bounds incoming protocol frames, not execution or observation life.
		scanner.Buffer(nil, 64*1024)
		if binding != nil {
			scanner.Buffer(nil, 8*1024*1024)
		}
		var reply struct {
			Type          string   `json:"type"`
			Protocol      string   `json:"protocol"`
			Subscriptions []string `json:"subscriptions"`
			Interceptors  []string `json:"interceptors"`
		}
		valid := scanner.Scan() && json.Unmarshal(scanner.Bytes(), &reply) == nil &&
			reply.Type == "initialized" && reply.Protocol == protocol &&
			negotiated(subscriptions, reply.Subscriptions) && negotiated(interceptors, reply.Interceptors)
		ready <- valid
		if !valid {
			return
		}
		// Child text and decoder/exec errors must never reach diagnostics.
		for scanner.Scan() {
			var frame struct {
				Type string `json:"type"`
			}
			graceful = json.Unmarshal(scanner.Bytes(), &frame) == nil && frame.Type == "detach"
			if graceful || binding == nil || binding.receive(scanner.Bytes()) != nil {
				return
			}
		}
	}()
	defer func() {
		cancel()
		child.closePipes()
		<-readDone
		child.close()
	}()
	ended := func(reason string) error {
		if parent.Err() != nil {
			return parent.Err()
		}
		select {
		case graceful := <-detached:
			if graceful {
				return nil
			}
		default:
		}
		return errors.New(reason)
	}
	startup := time.AfterFunc(10*time.Second, cancel)
	defer startup.Stop()
	encoder := json.NewEncoder(child.stdin)
	if err := encoder.Encode(struct {
		Type          string         `json:"type"`
		Protocol      string         `json:"protocol"`
		Subscriptions []string       `json:"subscriptions"`
		Interceptors  []string       `json:"interceptors,omitempty"`
		Options       map[string]any `json:"options"`
	}{"initialize", protocol, subscriptions, interceptors, entry.Options}); err != nil {
		return ended("initialization write failed or timed out")
	}
	select {
	case <-ctx.Done():
		return ended("negotiation failed, disconnected or timed out")
	case valid := <-ready:
		if !valid {
			return errors.New("executable did not negotiate ky-extension-v1 and requested hooks")
		}
	}
	startup.Stop()
	if ctx.Err() != nil {
		return ended("extension disconnected")
	}
	report(true, "")
	if binding != nil {
		close(binding.ready)
	}
	updates := make(chan application.Update)
	feedDone := make(chan struct{})
	go func() {
		defer close(feedDone)
		if !slices.Contains(subscriptions, "execution.state") {
			return
		}
		for {
			update, err := feed.Next(ctx)
			if err != nil {
				cancel()
				return
			}
			select {
			case updates <- update:
			case <-ctx.Done():
				return
			}
		}
	}()
	defer func() { cancel(); <-feedDone }()
	var outgoing <-chan any
	if binding != nil {
		outgoing = binding.out
	}
	for {
		var frame any
		select {
		case <-ctx.Done():
			return ended("extension feed ended or disconnected")
		case update := <-updates:
			frame = stateMessage(execution.Target, update)
		case frame = <-outgoing:
			if request, ok := frame.(transformRequest); ok {
				binding.mu.Lock()
				current := binding.pending != nil && binding.pending.Invocation == request.Invocation
				binding.mu.Unlock()
				if !current {
					continue // Never dispatch a request still queued after expiration.
				}
			}
		}
		if err := encoder.Encode(frame); err != nil {
			return ended("extension write failed or disconnected")
		}
	}
}

// Child owns explicit OS pipes: exec's implicit copying goroutines and a
// launcher's lifetime must not keep observer shutdown blocked.
type childProcess struct {
	command *exec.Cmd
	stdin   *os.File
	stdout  *os.File
}

func start(command *exec.Cmd) (*childProcess, error) {
	input, stdin, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer func() { _ = input.Close() }()
	stdout, output, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	defer func() { _ = output.Close() }()
	command.Stdin, command.Stdout = input, output
	// Nil stderr discards untrusted text without a pipe-copy goroutine.
	setProcessGroup(command)
	if err := command.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	return &childProcess{command: command, stdin: stdin, stdout: stdout}, nil
}

func (c *childProcess) closePipes() {
	_ = c.stdin.Close()
	_ = c.stdout.Close()
}

func (c *childProcess) close() {
	c.closePipes()
	// Let EOF finish cooperative children, then terminate the owned group. Keep
	// the leader unreaped until the last signal to prevent PID/group reuse.
	time.Sleep(time.Second)
	signalProcessGroup(c.command, false)
	time.Sleep(250 * time.Millisecond)
	signalProcessGroup(c.command, true)
	_ = c.command.Wait()
}
