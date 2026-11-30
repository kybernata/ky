package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// ToolCall is a fully assembled provider function call, never a stream delta.
type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// Message preserves tool correlation and reasoning needed for continuation.
type Message struct {
	Role             string     `json:"role"`
	Content          string     `json:"content"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	// Usage is deliberately never serialized. The same Message slice that the
	// engine persists and re-sends as model input carries this field, so a
	// non-"-" tag would put accounting bytes back into every request body.
	// Durable copies go through Engine.recordUsage as their own history record.
	Usage      *Usage              `json:"-"`
	Diagnostic *ProviderDiagnostic `json:"-"`
}

// Usage is optional provider-reported accounting, not an input-size guarantee:
// an endpoint may omit it, and it describes the request that produced it rather
// than the one about to be sent.
type Usage struct {
	PromptTokens            int `json:"prompt_tokens"`
	CompletionTokens        int `json:"completion_tokens"`
	CompletionTokensDetails *struct {
		ReasoningTokens *int `json:"reasoning_tokens,omitempty"`
	} `json:"completion_tokens_details,omitempty"`
}

// Provider selects one explicit OpenAI-compatible Chat Completions endpoint.
type Provider struct {
	Name    string
	BaseURL string
	Model   string
	// DisplayName and ModelDisplayName are the catalog's labels for this pair,
	// defaulted to the IDs when the definition declares none. They reach a footer
	// or extension, never a request or a stored identity.
	DisplayName      string
	ModelDisplayName string
	APIKey           string
	MaxTokens        int
	Client           *http.Client
	SessionID        string
	Tools            []json.RawMessage
	UserAgent        string
}

// chatRequest is the Chat Completions body ky sends. StreamOptions stays a
// pointer so an endpoint that rejects the field can be asked again without it.
type chatRequest struct {
	Model         string            `json:"model"`
	Messages      []Message         `json:"messages"`
	Tools         []json.RawMessage `json:"tools,omitempty"`
	Stream        bool              `json:"stream"`
	MaxTokens     int               `json:"max_tokens,omitempty"`
	StreamOptions *streamOptions    `json:"stream_options,omitempty"`
}

// streamOptions is the OpenAI-compatible streaming control block. Usage on a
// streamed response is only sent when it is requested.
type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// streamUsageRejected records endpoints that refused the optional
// stream_options field. It is keyed by endpoint because a rejection at one
// address is not evidence about another, and per-process rather than per-
// Provider so the value copies the engine makes cannot forget the answer.
var streamUsageRejected sync.Map

// usageRequested reports whether accounting should be asked for at endpoint.
func usageRequested(endpoint string) bool {
	_, rejected := streamUsageRejected.Load(endpoint)
	return !rejected
}

// providerErrorBodyLimit bounds how much of a rejection is read for diagnosis.
const providerErrorBodyLimit = 16 * 1024

// streamOptionsRefused reports whether a structured provider error says the
// optional accounting field is unsupported. Only the error envelope is read, so
// a proxy page or an unrelated complaint that happens to echo the field name
// cannot spend a second inference.
func streamOptionsRefused(body []byte) bool {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Param   string `json:"param"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return false
	}
	if strings.ToLower(envelope.Error.Param) == "stream_options" {
		return true
	}
	// The message alone is scanned: error.type is invalid_request_error for
	// almost every rejection, so widening with it would match anything.
	joined := strings.ToLower(envelope.Error.Message)
	if !strings.Contains(joined, "stream_options") {
		return false
	}
	for _, refusal := range []string{"unsupported", "not support", "unrecognized", "unknown", "unexpected", "invalid", "reject", "disallow", "cannot"} {
		if strings.Contains(joined, refusal) {
			return true
		}
	}
	return false
}

// startStream performs one streaming request and hands back the response for
// the caller to close, without interpreting the status.
func (p Provider) startStream(ctx context.Context, endpoint string, messages []Message, tools []json.RawMessage, includeUsage bool, diagnostic *ProviderDiagnostic) (*http.Response, error) {
	request := chatRequest{Model: p.Model, Messages: messages, Tools: tools, Stream: true, MaxTokens: p.MaxTokens}
	if includeUsage {
		request.StreamOptions = &streamOptions{IncludeUsage: true}
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	diagnostic.RequestHash = textHash(string(body))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	userAgent := p.UserAgent
	if userAgent == "" {
		userAgent = "ky/0.1-dev"
	}
	req.Header.Set("User-Agent", userAgent)
	if p.SessionID != "" {
		req.Header.Set("x-opencode-session", p.SessionID)
	}
	if p.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.APIKey)
	}
	client := p.Client
	if client == nil {
		client = http.DefaultClient
	}
	diagnostic.HTTPAttempts++
	return client.Do(req)
}

// DeltaKind classifies one streamed assistant fragment by what the model is
// doing while it arrives: composing reasoning, writing visible text, or
// spelling out a tool call. Consumers display or ignore each kind, but the
// classification is part of the stream contract: it is the only moment the
// distinction is directly observable.
type DeltaKind uint8

const (
	// DeltaContent is visible answer text.
	DeltaContent DeltaKind = iota
	// DeltaReasoning is a reasoning fragment the endpoint reports before or
	// beside the answer.
	DeltaReasoning
	// DeltaToolCall marks a fragment composing a tool call.
	DeltaToolCall
)

// Complete sends one model request per call and never retries a response that
// began streaming: a truncated response cannot authorize a tool. The one
// permitted resend happens before any stream byte exists, to drop an optional
// field the endpoint refuses.
func (p Provider) Complete(ctx context.Context, messages []Message, progress func(DeltaKind, string)) (result Message, resultErr error) {
	result = Message{Role: "assistant"}
	diagnostic := &ProviderDiagnostic{Model: p.Model, MaxTokens: p.MaxTokens}
	result.Diagnostic = diagnostic
	defer func() {
		diagnostic.Usage = result.Usage
		if resultErr != nil {
			diagnostic.Error = p.scrubDiagnostic(resultErr.Error())
			if len(diagnostic.Error) > 2048 {
				diagnostic.Error = strings.ToValidUTF8(diagnostic.Error[:2048], "") + "...[truncated]"
			}
		} else {
			diagnostic.Frames = nil // Successful attempts need metadata, not duplicate transcripts.
		}
	}()
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" {
		return result, errors.New("base URL must be an http(s) API prefix without credentials or query parameters")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/chat/completions"
	tools := p.Tools
	if tools == nil {
		tools = ToolDefinitions()
	}
	endpoint := u.String()
	askForUsage := usageRequested(endpoint)
	var resp *http.Response
	for {
		next, err := p.startStream(ctx, endpoint, messages, tools, askForUsage, diagnostic)
		if err != nil {
			return result, err
		}
		diagnostic.HTTPStatus = next.StatusCode
		if next.StatusCode == http.StatusOK {
			resp = next
			defer func() { _ = next.Body.Close() }()
			break
		}
		detail, readErr := io.ReadAll(io.LimitReader(next.Body, providerErrorBodyLimit+1))
		_ = next.Body.Close()
		// An endpoint that refuses the optional accounting field is corrected
		// once, and only where no streamed content exists to duplicate. The
		// memo makes that a per-endpoint decision instead of a per-request cost;
		// every other rejection still surfaces through the redacted diagnostic.
		if askForUsage && readErr == nil && streamOptionsRefused(detail) {
			diagnostic.UsageFallback = true
			streamUsageRejected.Store(endpoint, true)
			askForUsage = false
			continue
		}
		next.Body = io.NopCloser(bytes.NewReader(detail))
		return result, p.responseError(next, messages)
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		return result, errors.New("provider did not return an SSE stream")
	}
	reader := bufio.NewReader(resp.Body)
	var event []string
	finish := ""
	calls := map[int]*ToolCall{}
	process := func(data string) (bool, error) {
		diagnostic.capture(p.scrubDiagnostic(data))
		if data == "[DONE]" {
			diagnostic.Done = true
			return true, nil
		}
		var frame struct {
			Error   json.RawMessage `json:"error"`
			Usage   *Usage          `json:"usage"`
			Choices []struct {
				Index int `json:"index"`
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index int `json:"index"`
						ToolCall
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			return false, fmt.Errorf("invalid provider stream: %w", err)
		}
		if len(frame.Error) > 0 && string(frame.Error) != "null" {
			return false, errors.New("provider stream reported an error")
		}
		if frame.Usage != nil {
			result.Usage = frame.Usage
		}
		for _, choice := range frame.Choices {
			if choice.Index != 0 {
				continue
			}
			result.Content += choice.Delta.Content
			result.ReasoningContent += choice.Delta.ReasoningContent
			if progress != nil {
				if choice.Delta.ReasoningContent != "" {
					progress(DeltaReasoning, choice.Delta.ReasoningContent)
				}
				if choice.Delta.Content != "" {
					progress(DeltaContent, choice.Delta.Content)
				}
				if len(choice.Delta.ToolCalls) > 0 {
					progress(DeltaToolCall, "")
				}
			}
			for _, delta := range choice.Delta.ToolCalls {
				diagnostic.ToolDeltas++
				if delta.Type != "" && delta.Type != "function" {
					return false, errors.New("unsupported provider tool type")
				}
				if calls[delta.Index] == nil {
					calls[delta.Index] = &ToolCall{Type: "function"}
				}
				c := calls[delta.Index]
				c.ID += delta.ID
				c.Function.Name += delta.Function.Name
				c.Function.Arguments += delta.Function.Arguments
				diagnostic.ToolCount = len(calls)
			}
			if choice.FinishReason != "" {
				finish = choice.FinishReason
				diagnostic.FinishReason = p.scrubDiagnostic(finish)
				if len(diagnostic.FinishReason) > 256 {
					diagnostic.FinishReason = strings.ToValidUTF8(diagnostic.FinishReason[:256], "") + "...[truncated]"
				}
			}
		}
		return false, nil
	}
	for {
		line, readErr := reader.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "data:") {
			event = append(event, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
		if (line == "" || readErr != nil) && len(event) > 0 {
			done, err := process(strings.Join(event, "\n"))
			event = nil
			if err != nil {
				return result, err
			}
			if done {
				break
			}
		}
		if readErr != nil {
			diagnostic.EOF = errors.Is(readErr, io.EOF)
			if !errors.Is(readErr, io.EOF) {
				return result, readErr
			}
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	diagnostic.ToolCount = len(calls)
	if finish != "stop" && finish != "tool_calls" {
		return result, fmt.Errorf("provider output incomplete: finish_reason=%q", finish)
	}
	seen := map[string]bool{}
	for index := range len(calls) {
		call := calls[index]
		if call == nil || call.ID == "" || seen[call.ID] || call.Function.Name == "" || !json.Valid([]byte(call.Function.Arguments)) {
			return result, errors.New("incomplete or duplicate tool call")
		}
		seen[call.ID] = true
		result.ToolCalls = append(result.ToolCalls, *call)
	}
	if (finish == "tool_calls") != (len(calls) > 0) {
		return result, errors.New("tool calls disagree with provider finish reason")
	}
	return result, nil
}

var (
	diagnosticURL        = regexp.MustCompile(`(?i)https?://[^\s"'<>]+`)
	diagnosticCredential = regexp.MustCompile(`(?i)\b(?:bearer\s+|(?:authorization|api[_-]?key|token|password|secret)\s*["']?\s*[:=]\s*)(?:(?:bearer|basic)\s+)?(?:"[^"]*"|'[^']*'|[^\s,;}]+)`)
	diagnosticRequest    = regexp.MustCompile(`(?is)\b(?:request[_ -]?(?:body|headers)|messages|prompt|headers)\s*["']?\s*[:=].*`)
)

// Only structured OpenAI error fields are diagnostic input, never a raw proxy
// page or arbitrary nested metadata. Redaction is best effort for free-form
// provider prose; known credentials and request content are removed explicitly.
func (p Provider) responseError(resp *http.Response, messages []Message) error {
	base := fmt.Sprintf("provider HTTP %d (no automatic retry)", resp.StatusCode)
	const limit = providerErrorBodyLimit
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit {
		return errors.New(base + "; provider details unavailable or too large (body withheld)")
	}
	var envelope struct {
		Error map[string]json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil || len(envelope.Error) == 0 {
		return errors.New(base + "; no structured provider error (body withheld)")
	}
	var fields []string
	for _, name := range []string{"message", "type", "code", "param"} {
		var value string
		if json.Unmarshal(envelope.Error[name], &value) != nil || value == "" {
			continue
		}
		for _, message := range messages {
			for _, text := range []string{message.Content, message.ReasoningContent} {
				if text != "" {
					value = strings.ReplaceAll(value, text, "[request content withheld]")
				}
			}
		}
		for _, secret := range []string{p.APIKey, p.SessionID} {
			if secret != "" {
				value = strings.ReplaceAll(value, secret, "[redacted]")
			}
		}
		value = diagnosticRequest.ReplaceAllString(value, "[request details withheld]")
		value = diagnosticURL.ReplaceAllString(value, "[URL withheld]")
		value = diagnosticCredential.ReplaceAllString(value, "[credential withheld]")
		value = strconv.QuoteToASCII(value)
		if len(value) > 512 {
			const suffix = "...[truncated]"
			value = value[:512-len(suffix)] + suffix
		}
		fields = append(fields, name+"="+value)
	}
	if len(fields) == 0 {
		return errors.New(base + "; no supported provider error fields (body withheld)")
	}
	return errors.New(base + ": " + strings.Join(fields, " "))
}
