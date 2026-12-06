package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/harness"
)

// Host shares one negotiated child per registration between observation and
// transformation. Construction starts no child and receives no draft text.
type Host struct {
	Plugins []application.Plugin
	hooks   []*binding
}

type binding struct {
	name     string
	source   string
	hook     config.TransformHook
	ready    chan struct{}
	done     chan struct{}
	out      chan any
	mu       sync.Mutex
	pending  *transformRequest
	response chan transformResponse
}

type transformRequest struct {
	Type       string                   `json:"type"`
	Target     harness.Target           `json:"target"`
	Reference  harness.MessageReference `json:"reference"`
	Invocation string                   `json:"invocation_id"`
	Text       string                   `json:"text"`
}

type transformResponse struct {
	Type       string                   `json:"type"`
	Target     harness.Target           `json:"target"`
	Reference  harness.MessageReference `json:"reference"`
	Invocation string                   `json:"invocation_id"`
	Action     string                   `json:"action"`
	Text       json.RawMessage          `json:"text,omitempty"`
}

// New selects only configured input.transform hooks. Source names come from
// the same config provenance API used by Skills; no child options/env persist.
func New(entries map[string]config.ExtensionConfig, sources map[string]string) *Host {
	h := &Host{}
	bindings := map[string]*binding{}
	for name, entry := range entries {
		if hook, ok := entry.Hooks.Interceptors["input.transform"]; entry.Enabled && ok {
			b := &binding{name: name, source: sources[name], hook: hook, ready: make(chan struct{}), done: make(chan struct{}), out: make(chan any, 1)}
			bindings[name] = b
			h.hooks = append(h.hooks, b)
		}
	}
	sort.Slice(h.hooks, func(i, j int) bool {
		a, b := h.hooks[i], h.hooks[j]
		if a.hook.Order != b.hook.Order {
			return a.hook.Order < b.hook.Order
		}
		return a.name < b.name
	})
	h.Plugins = plugins(entries, bindings)
	return h
}

// Transform returns nil when no modifier is enabled; normal input then retains
// the original no-transform history format and behavior.
func (h *Host) Transform() func(context.Context, harness.Command, *harness.InputTransform, func() error) error {
	if len(h.hooks) == 0 {
		return nil
	}
	return func(ctx context.Context, c harness.Command, input *harness.InputTransform, capture func() error) error {
		for _, b := range h.hooks {
			request := transformRequest{Type: "input.transform", Target: c.Target, Reference: input.Reference, Invocation: harness.ID(), Text: input.Input}
			step := harness.TransformStep{Extension: b.name, Invocation: request.Invocation, Order: b.hook.Order, Source: b.source, Original: input.Input, Input: input.Input, Outcome: "uncertain"}
			input.Steps = append(input.Steps, step)
			if err := capture(); err != nil {
				return errors.New("input.transform evidence capture failed; no new hook invoked")
			}
			text, action, err := b.invoke(ctx, request)
			if err == nil {
				step.Input, step.Outcome = text, action
				input.Input = text
			}
			input.Steps[len(input.Steps)-1] = step
			if captureErr := capture(); captureErr != nil {
				return errors.New("input.transform result capture failed; do not replay this invocation")
			}
			if err != nil {
				return fmt.Errorf("extension %s input.transform %s; submission not included; fix/disable the hook and deliberately submit again with a new identity", b.name, err)
			}
		}
		return nil
	}
}

func (b *binding) invoke(parent context.Context, request transformRequest) (string, string, error) {
	timeout := 5 * time.Second
	if b.hook.TimeoutMS != nil {
		// Saturate at the duration representation, rather than overflow a
		// positive configuration into an immediate negative deadline.
		timeout = time.Duration(min(int64(*b.hook.TimeoutMS), int64((1<<63-1)/time.Millisecond))) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	select {
	case <-ctx.Done():
		return "", "", errors.New("canceled or deadline exceeded")
	case <-b.done:
		return "", "", errors.New("unavailable")
	case <-b.ready:
	}
	response := make(chan transformResponse, 1)
	b.mu.Lock()
	b.pending, b.response = &request, response
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.pending, b.response = nil, nil
		b.mu.Unlock()
	}()
	select {
	case b.out <- request:
	case <-ctx.Done():
		return "", "", errors.New("canceled or deadline exceeded")
	case <-b.done:
		return "", "", errors.New("disconnected")
	}
	select {
	case reply := <-response:
		if ctx.Err() != nil {
			return "", "", errors.New("canceled or deadline exceeded")
		}
		if reply.Action == "unchanged" && len(reply.Text) == 0 {
			return request.Text, "unchanged", nil
		}
		var text string
		if reply.Action == "replace" && json.Unmarshal(reply.Text, &text) == nil && utf8.ValidString(text) && strings.TrimSpace(text) != "" {
			return text, "replace", nil
		}
		return "", "", errors.New("invalid response")
	case <-ctx.Done():
		// This is a best-effort notification, not evidence that the child
		// canceled any effects. Correlation fencing below rejects late replies.
		select {
		case b.out <- struct {
			Type       string                   `json:"type"`
			Target     harness.Target           `json:"target"`
			Reference  harness.MessageReference `json:"reference"`
			Invocation string                   `json:"invocation_id"`
		}{"input.transform.cancel", request.Target, request.Reference, request.Invocation}:
		default:
		}
		return "", "", errors.New("canceled or deadline exceeded")
	case <-b.done:
		return "", "", errors.New("disconnected")
	}
}

func (b *binding) receive(frame []byte) error {
	var reply transformResponse
	decoder := json.NewDecoder(bytes.NewReader(frame))
	decoder.DisallowUnknownFields()
	if !utf8.Valid(frame) || decoder.Decode(&reply) != nil || decoder.Decode(new(any)) != io.EOF || reply.Type != "input.transform.result" {
		return errors.New("invalid transform frame")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	request := b.pending
	if request == nil || reply.Invocation != request.Invocation {
		return nil // Expired/unsolicited IDs cannot affect any admitted input.
	}
	if reply.Target != request.Target || reply.Reference != request.Reference {
		return errors.New("wrong transform correlation")
	}
	select {
	case b.response <- reply:
	default:
		return errors.New("duplicate transform response")
	}
	return nil
}

func negotiated(requested, selected []string) bool {
	return len(requested) == len(selected) && slices.Equal(requested, selected)
}
