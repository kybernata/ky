// observer is a standalone executable extension using only the documented Ky
// JSON-lines protocol. It exposes no model tools and imports no Ky internals.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	output := flag.String("output", "", "replace this file with the latest qualified snapshot or gap (not a replay log)")
	flag.Parse()
	if *output == "" {
		return errors.New("--output is required")
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(nil, 4*1024*1024)
	var hello struct {
		Type          string   `json:"type"`
		Protocol      string   `json:"protocol"`
		Subscriptions []string `json:"subscriptions"`
	}
	if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &hello) != nil || hello.Type != "initialize" || hello.Protocol != "ky-extension-v1" || len(hello.Subscriptions) != 1 || hello.Subscriptions[0] != "execution.state" {
		return errors.New("unsupported host protocol or subscription")
	}
	if _, err := fmt.Fprintln(os.Stdout, `{"type":"initialized","protocol":"ky-extension-v1","subscriptions":["execution.state"]}`); err != nil {
		return err
	}
	for scanner.Scan() {
		var frame struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(scanner.Bytes(), &frame) != nil || frame.Type != "execution.state" {
			return errors.New("unsupported observation frame")
		}
		// Atomic replacement keeps one sample, with owner-only file permissions.
		// Never mistake this disposable presentation for history or an event log.
		if err := replace(*output, append(append([]byte(nil), scanner.Bytes()...), '\n')); err != nil {
			return err
		}
	}
	return scanner.Err() // EOF is orderly host detach
}

func replace(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".ky-observer-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
