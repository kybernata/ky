package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/kybernata/ky/config"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

// stdio owns the local pipes, not just the launcher PID. In particular, closing
// stdin must unblock a full-pipe write even if a descendant retains its reader.
// IOTransport keeps the SDK's protocol-version and cancellation machinery intact.
type stdio struct {
	schemaCapture
	command *exec.Cmd
	stdin   *os.File
	stdout  io.ReadCloser
	once    sync.Once
	scanner *bufio.Scanner
	pending bytes.Reader
}

func startProcess(connection *config.Connection, directory string) (*stdio, error) {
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
				return nil, fmt.Errorf("environment reference %q is not set", *mapping.FromEnv)
			}
		default:
			return nil, errors.New("environment mappings require exactly one of value or from_env")
		}
		env = append(env, key+"="+value)
	}
	// Startup context does not own the process lifetime. Nil Stderr discards
	// diagnostics without a copying goroutine that descendants could retain.
	command := exec.Command(connection.Command, connection.Args...)
	command.Dir, command.Env = directory, env
	transport, err := startStdio(command)
	if err != nil {
		return nil, errors.New("could not start executable (check command, permissions and environment)")
	}
	return transport, nil
}

func startStdio(command *exec.Cmd) (*stdio, error) {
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
	setProcessGroup(command)
	if err := command.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(nil, protocol.DefaultMaxLineLength+1)
	return &stdio{command: command, stdin: stdin, stdout: stdout, scanner: scanner}, nil
}

func (s *stdio) Close() error {
	s.once.Do(func() {
		_ = s.stdin.Close()
		_ = s.stdout.Close()
		// Allow EOF shutdown, then TERM, then KILL. Keep the leader unreaped
		// until the last group signal so its PID/group cannot be reused for
		// unrelated work between signals. No unbounded Cmd.Wait pipe copies.
		timer := time.NewTimer(time.Second)
		<-timer.C
		signalProcessGroup(s.command, false)
		timer.Reset(250 * time.Millisecond)
		<-timer.C
		signalProcessGroup(s.command, true)
		_ = s.command.Wait()
	})
	return nil
}

func (s *stdio) Write(p []byte) (int, error) {
	// Only startup discovery uses tools/list, serially. Correlate the raw
	// schema snapshot with its request ID, not unsolicited server messages.
	var request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(p, &request) == nil && request.Method == "tools/list" {
		s.mu.Lock()
		s.listID, s.schemas = request.ID, nil
		s.mu.Unlock()
	}
	return s.stdin.Write(p)
}

func (s *stdio) Read(p []byte) (int, error) {
	if s.pending.Len() == 0 {
		if !s.scanner.Scan() {
			if err := s.scanner.Err(); err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		frame := s.scanner.Bytes()
		// The SDK decodes InputSchema through any/float64. Retain raw JSON
		// before that boundary; decoding the SDK's value again is too late.
		// Legacy MCP permits response batches, so inspect each element too.
		var batch []json.RawMessage
		trimmed := bytes.TrimSpace(frame)
		if len(trimmed) > 0 && trimmed[0] == '[' && json.Unmarshal(frame, &batch) == nil {
			for _, response := range batch {
				s.captureSchemas(response)
			}
		} else {
			s.captureSchemas(frame)
		}
		s.pending.Reset(append(bytes.Clone(frame), '\n'))
	}
	return s.pending.Read(p)
}

// schemaCapture retains the startup page before the SDK decodes InputSchema
// through any/float64. Both transports use the same raw response contract.
type schemaCapture struct {
	mu      sync.Mutex
	listID  json.RawMessage
	schemas map[string]json.RawMessage
}

func (s *schemaCapture) captureSchemas(frame []byte) {
	var response struct {
		ID     json.RawMessage `json:"id"`
		Method json.RawMessage `json:"method"`
		Error  json.RawMessage `json:"error"`
		Result *struct {
			Tools []struct {
				Name        string          `json:"name"`
				InputSchema json.RawMessage `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	// Request IDs are independent in each direction: a server request can
	// share our tools/list ID without being its successful response.
	if json.Unmarshal(frame, &response) != nil || len(response.ID) == 0 || len(response.Method) != 0 || len(response.Error) != 0 || response.Result == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !bytes.Equal(response.ID, s.listID) {
		return
	}
	s.schemas = make(map[string]json.RawMessage, len(response.Result.Tools))
	for _, tool := range response.Result.Tools {
		s.schemas[tool.Name] = tool.InputSchema
	}
}

func (s *schemaCapture) schema(name string) json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.schemas[name]
}
