// A standalone text-only Ky interceptor. Build and deliberately register it;
// it is neither an MCP tool nor an in-process application plugin.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"os"
)

func main() {
	prefix := flag.String("prefix", "", "text to prepend to admitted input")
	suffix := flag.String("suffix", "", "text to append to admitted input")
	flag.Parse()
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(nil, 8*1024*1024)
	encoder := json.NewEncoder(os.Stdout)
	initialized := false
	for scanner.Scan() {
		var frame struct {
			Type          string          `json:"type"`
			Protocol      string          `json:"protocol"`
			Subscriptions []string        `json:"subscriptions"`
			Interceptors  []string        `json:"interceptors"`
			Target        json.RawMessage `json:"target"`
			Reference     json.RawMessage `json:"reference"`
			Invocation    string          `json:"invocation_id"`
			Text          string          `json:"text"`
		}
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			os.Exit(1)
		}
		if !initialized {
			if frame.Type != "initialize" || frame.Protocol != "ky-extension-v1" || len(frame.Interceptors) != 1 || frame.Interceptors[0] != "input.transform" {
				os.Exit(1)
			}
			if encoder.Encode(map[string]any{"type": "initialized", "protocol": frame.Protocol, "subscriptions": frame.Subscriptions, "interceptors": frame.Interceptors}) != nil {
				os.Exit(1)
			}
			initialized = true
			continue
		}
		// Observations and cancellation carry no work for this immediate pure
		// transformation. They never trigger another request or a model call.
		if frame.Type != "input.transform" {
			continue
		}
		response := map[string]any{"type": "input.transform.result", "target": frame.Target, "reference": frame.Reference, "invocation_id": frame.Invocation, "action": "unchanged"}
		if *prefix != "" || *suffix != "" {
			response["action"], response["text"] = "replace", *prefix+frame.Text+*suffix
		}
		if encoder.Encode(response) != nil {
			os.Exit(1)
		}
	}
	if scanner.Err() != nil {
		os.Exit(1)
	}
}
