package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// PortRequestRef namespaces one immutable integration request, not an RPC.
type PortRequestRef struct {
	Scope string `json:"scope"`
	ID    string `json:"id"`
}

// IntegrationContext preserves integration-owned meaning without interpreting it.
type IntegrationContext struct {
	Binding       string `json:"binding"`
	MessageHandle string `json:"message_handle"`
	ReplyHandle   string `json:"reply_handle,omitempty"`
	Origin        struct {
		Label string `json:"label"`
		Basis string `json:"basis"`
	} `json:"origin"`
	InReplyTo *struct {
		MessageHandle string          `json:"message_handle"`
		LocalRequest  *PortRequestRef `json:"local_request,omitempty"`
	} `json:"in_reply_to,omitempty"`
}

type (
	portBinding struct {
		Binding string `json:"binding"`
		Scope   string `json:"scope"`
	}
	portOffer struct {
		Handle  string   `json:"handle"`
		Timings []string `json:"timings"`
	}
)

type portRecipient struct {
	Handle string      `json:"handle"`
	Name   string      `json:"name"`
	Label  string      `json:"label"`
	Offers []portOffer `json:"offers"`
}
type portInput struct {
	Recipient   string `json:"recipient,omitempty"`
	ReplyHandle string `json:"reply_handle,omitempty"`
	Offer       string `json:"offer"`
	Text        string `json:"text"`
	When        string `json:"when"`
}

// PortSend journals the original request before calling an optional integration.
type PortSend struct {
	Request  PortRequestRef `json:"request"`
	Binding  string         `json:"binding"`
	Run      string         `json:"run_id"`
	ToolCall string         `json:"tool_call_id"`
	Kind     string         `json:"kind"`
	Input    portInput      `json:"input"`
	// Name is the recipient's display name when it was resolved, for the
	// sender's status line. It is not identity and the Edge ignores it.
	Name  string          `json:"recipient_name,omitempty"`
	Phase string          `json:"phase"`
	View  json.RawMessage `json:"view,omitempty"`
	Error string          `json:"error,omitempty"`
}

// ConfigureMessagingPort selects an integration explicitly, before starting work.
// Empty preserves the standalone native backend; failures never select fallback.
func (e *Engine) ConfigureMessagingPort(socket string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.MessagingPort = socket
	e.configureToolDefinitions()
}

func portToolDefinitions() []json.RawMessage {
	// File/bash policy and definitions are unchanged. Only remote addressing
	// belongs to the chosen backend, so the model never invents a source.
	definitions := localToolDefinitions()
	for _, definition := range []string{
		`{"name":"list_recipients","description":"Discover recipients through the configured integration with integration-owned is_self markers. Each has a name (edge/harness/directory/title), its Edge, harness, directory name and offers. Optional filters match ignoring case. Self remains sendable. Handles pin targets for this session only; discovery does not launch work.","parameters":{"type":"object","properties":{"edge":{"type":"string"},"harness":{"type":"string"},"directory":{"type":"string"}},"additionalProperties":false}}`,
		`{"name":"describe_recipient","description":"Refresh offers for the same recipient or reply handle, or resolve a recipient name. Never follows a replacement execution or sends input.","parameters":{"type":"object","properties":{"handle":{"type":"string"}},"required":["handle"],"additionalProperties":false}}`,
		`{"name":"send_message","description":"Explicit peer communication through the configured integration. to is a handle from this session's listing, a recipient name, its trailing part ending in the title, or a Thread ID; a name must match exactly one recipient of a fresh listing. Returns admission/evidence, not an answer. Default next_model_boundary; after_current_run waits for that native run. Explicit native_default selects a weaker native offer, never a fallback. When admission is unknown, Ky has already inspected the same request once: never resend it or offer a resend; inspect_message shows its progress.","parameters":{"type":"object","properties":{"to":{"type":"string"},"offer":{"type":"string"},"text":{"type":"string"},"when":{"type":"string","enum":["next_model_boundary","after_current_run","native_default"]}},"required":["to","text"],"additionalProperties":false}}`,
		`{"name":"inspect_message","description":"Inspect an original outgoing request without resending or waking work. Request identity remains valid across reconnect and intentional resume.","parameters":{"type":"object","properties":{"request":{"type":"object","properties":{"scope":{"type":"string"},"id":{"type":"string"}},"required":["scope","id"],"additionalProperties":false}},"required":["request"],"additionalProperties":false}}`,
		`{"name":"reply","description":"Explicitly reply to a local incoming message reference. Uses its retained opaque reply context, not a model-written sender or callback. Ordinary assistant prose is not sent. Explicit native_default selects a weaker native offer, never a fallback. When admission is unknown, Ky has already inspected the same request once: never resend the reply or offer a resend; inspect_message shows its progress.","parameters":{"type":"object","properties":{"reference":{"type":"object","properties":{"target":{"type":"object","properties":{"store_id":{"type":"string"},"conversation_id":{"type":"string"},"execution_id":{"type":"string"}},"required":["store_id","conversation_id","execution_id"],"additionalProperties":false},"caller_id":{"type":"string"},"command_id":{"type":"string"}},"required":["target","caller_id","command_id"],"additionalProperties":false},"offer":{"type":"string"},"text":{"type":"string"},"when":{"type":"string","enum":["next_model_boundary","after_current_run","native_default"]}},"required":["reference","text"],"additionalProperties":false}}`,
	} {
		definitions = append(definitions, json.RawMessage(`{"type":"function","function":`+definition+`}`))
	}
	return definitions
}

func (e *Engine) bindPort(ctx context.Context) (portBinding, error) {
	var binding portBinding
	_, err := nativeRequest(ctx, e.MessagingPort, "POST", "/bind", e.Target, &binding)
	if err == nil && (binding.Binding == "" || binding.Scope == "") {
		err = errors.New("integration binding unavailable")
	}
	return binding, err
}

func (e *Engine) portTool(ctx context.Context, run string, call ToolCall) (string, error) {
	var args struct {
		To        string           `json:"to"`
		Offer     string           `json:"offer"`
		Text      string           `json:"text"`
		When      string           `json:"when"`
		Handle    string           `json:"handle"`
		Reference MessageReference `json:"reference"`
		Request   PortRequestRef   `json:"request"`
		Edge      string           `json:"edge"`
		Harness   string           `json:"harness"`
		Directory string           `json:"directory"`
	}
	decoder := json.NewDecoder(strings.NewReader(call.Function.Arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return "", err
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return "", ErrInvalid
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(call.Function.Arguments), &fields) != nil || fields == nil {
		return "", ErrInvalid
	}
	allowed := map[string]bool{}
	switch call.Function.Name {
	case "list_recipients":
		allowed = map[string]bool{"edge": true, "harness": true, "directory": true}
	case "describe_recipient":
		allowed = map[string]bool{"handle": true}
		if args.Handle == "" {
			return "", ErrInvalid
		}
	case "send_message":
		allowed = map[string]bool{"to": true, "offer": true, "text": true, "when": true}
		if args.To == "" {
			return "", ErrInvalid
		}
	case "reply":
		allowed = map[string]bool{"reference": true, "offer": true, "text": true, "when": true}
		if !validReference(args.Reference) {
			return "", ErrInvalid
		}
	case "inspect_message":
		allowed = map[string]bool{"request": true}
		if args.Request.Scope == "" || args.Request.ID == "" {
			return "", ErrInvalid
		}
	}
	for key, value := range fields {
		if !allowed[key] || string(value) == "null" {
			return "", ErrInvalid
		}
	}
	snapshot, err := e.Messages()
	if err != nil {
		return "", err
	}
	// refresh inspects an original request and saves what it shows. It never
	// sends: the Edge maps one request key to one Hub operation.
	refresh := func(old PortSend) (PortSend, error) {
		var view json.RawMessage
		_, err := nativeRequest(ctx, e.MessagingPort, "POST", "/inspect", map[string]any{"binding": old.Binding, "request": old.Request}, &view)
		if err != nil {
			old.Error = "inspection unavailable; retained evidence unchanged (" + err.Error() + ")"
			if !refused(old) {
				old.Error += ": " + uncertainSend
			}
		} else {
			old.View, old.Error = view, ""
			if old.Phase != "refused" {
				old.Phase = "observed"
			}
			if admissionState(view) == "unknown" {
				old.Error = "admission still unknown: " + uncertainSend
			}
		}
		return old, e.Store.Append(e.Session.ID, run, "port_send", old)
	}
	// Resolve old invocations before rebinding or looking up new offers.
	for _, old := range snapshot.PortOutgoing {
		if (call.Function.Name == "inspect_message" && old.Request == args.Request) || (old.Run == run && old.ToolCall == call.ID) {
			old, err := refresh(old)
			if err != nil {
				return "", err
			}
			return string(mustJSON(old)), nil
		}
	}
	if call.Function.Name == "inspect_message" {
		return "", errors.New("original integration request not recorded locally")
	}
	binding, err := e.bindPort(ctx)
	if err != nil {
		return "", err
	}
	// Listing and describing only read, so a failure sent nothing and a
	// retry is safe; the error says so, since the model cannot tell.
	read := func(path string, input map[string]any, output any) error {
		input["binding"] = binding.Binding
		if _, err := nativeRequest(ctx, e.MessagingPort, "POST", path, input, output); err != nil {
			return fmt.Errorf("%w; nothing was sent and this lookup only reads, so retrying it is safe", err)
		}
		return nil
	}
	if call.Function.Name == "list_recipients" {
		var v json.RawMessage
		filter := map[string]any{}
		for key, value := range map[string]string{"edge": args.Edge, "harness": args.Harness, "directory": args.Directory} {
			if value != "" {
				filter[key] = value
			}
		}
		err := read("/recipients", filter, &v)
		return string(v), err
	}
	if call.Function.Name == "describe_recipient" {
		var v json.RawMessage
		err := read("/describe", map[string]any{"handle": args.Handle}, &v)
		return string(v), err
	}
	input := portInput{Recipient: args.To, Offer: args.Offer, Text: args.Text, When: args.When}
	if input.When == "" {
		input.When = "next_model_boundary"
	}
	if strings.TrimSpace(input.Text) == "" || (input.When != "next_model_boundary" && input.When != "after_current_run" && input.When != "native_default") {
		return "", ErrInvalid
	}
	handle := input.Recipient
	if call.Function.Name == "reply" {
		var integration *IntegrationContext
		for _, incoming := range snapshot.Incoming {
			if incoming.Reference == args.Reference {
				integration = incoming.Command.Integration
				break
			}
		}
		if integration == nil || integration.ReplyHandle == "" || integration.Binding != binding.Binding {
			return "", errors.New("reply context unavailable for this source binding")
		}
		input.Recipient, input.ReplyHandle = "", integration.ReplyHandle
		handle = input.ReplyHandle
	}
	if handle == "" {
		return "", ErrInvalid
	}
	// A name resolves against a fresh listing to one recipient, whose handle
	// pins the execution it chose; the send names that handle, never the
	// name, so it cannot follow a replacement.
	var recipient portRecipient
	if err := read("/describe", map[string]any{"handle": handle}, &recipient); err != nil {
		return "", err
	}
	if call.Function.Name == "send_message" {
		input.Recipient = recipient.Handle
	}
	matching := []portOffer{}
	var timings []string
	for _, offer := range recipient.Offers {
		for _, timing := range offer.Timings {
			if !slices.Contains(timings, timing) {
				timings = append(timings, timing)
			}
			if timing == input.When && (input.Offer == "" || offer.Handle == input.Offer) {
				matching = append(matching, offer)
				break
			}
		}
	}
	switch {
	case len(recipient.Offers) == 0:
		return "", errors.New("nothing was sent: this recipient has no current delivery offer; it may have ended, been replaced or not permit messages. List recipients again rather than resending to this handle")
	case len(matching) == 0:
		return "", fmt.Errorf("nothing was sent: this recipient offers when=%s, not %s; choose one explicitly", strings.Join(timings, " or when="), input.When)
	case len(matching) > 1:
		return "", errors.New("nothing was sent: several delivery offers match; pass offer with one of their handles")
	}
	input.Offer = matching[0].Handle
	send := PortSend{Request: PortRequestRef{binding.Scope, ID()}, Binding: binding.Binding, Run: run, ToolCall: call.ID, Kind: call.Function.Name, Input: input, Name: recipient.Name, Phase: "intended"}
	// A model that resends after an uncertain result would create a new
	// request and could deliver twice. An identical earlier request that
	// may still take effect is inspected and returned instead; only one
	// known to be refused lets the same message go again.
	for _, old := range snapshot.PortOutgoing {
		if old.Kind != send.Kind || old.Input != send.Input || settled(old) {
			continue
		}
		old, err := refresh(old)
		if err != nil {
			return "", err
		}
		if !refused(old) {
			old.Error = "not sent again: an identical earlier request may still take effect, and this result is its inspection. Do not resend it or offer a resend; tell the person it is not confirmed yet"
			return string(mustJSON(old)), nil
		}
	}
	if err := e.Store.Append(e.Session.ID, run, "port_send", send); err != nil {
		return "", err
	}
	send.Phase = "dispatch_entered"
	if err := e.Store.Append(e.Session.ID, run, "port_send", send); err != nil {
		return "", err
	}
	_, err = nativeRequest(ctx, e.MessagingPort, "POST", "/"+send.Kind, send, &send.View)
	if err == nil {
		send.Phase = "observed"
	}
	// An answered send can still leave admission unknown, as when the Hub's
	// response was lost; it is settled exactly like a failed call.
	if err != nil || admissionState(send.View) == "unknown" {
		// Inspect the same request once. A completed refusal with no
		// recorded request sent nothing; anything else may still arrive.
		var view json.RawMessage
		var refusal, missing *nativeFailure
		_, inspectErr := nativeRequest(ctx, e.MessagingPort, "POST", "/inspect", map[string]any{"binding": send.Binding, "request": send.Request}, &view)
		switch {
		case inspectErr == nil:
			send.View, send.Phase = view, "observed"
			if admissionState(view) == "unknown" {
				send.Error = "admission unknown after one inspection: " + uncertainSend
			}
		case err == nil:
			send.Error = "admission unknown, and inspecting it failed (" + inspectErr.Error() + "): " + uncertainSend
		case errors.As(err, &refusal) && errors.As(inspectErr, &missing) && strings.Contains(missing.code, "no rows"):
			send.Phase, send.Error = "refused", "nothing was sent: "+refusal.code
		default:
			send.Error = "integration response unknown (" + err.Error() + "): " + uncertainSend
		}
	}
	if send.Error == "" && admissionState(send.View) == "refused" {
		send.Error = "nothing was sent: the Hub refused this request (" + admissionReason(send.View) + "). If it names a changed or replaced recipient, list recipients again and choose; never retarget on your own"
	}
	if err := e.Store.Append(e.Session.ID, run, "port_send", send); err != nil {
		return "original integration request: " + string(mustJSON(send.Request)), err
	}
	return string(mustJSON(send)), nil
}

// messagingListingNote tells an agent when peers can find this session, for
// whoami. The Edge publishes a session only from a directory inside one of
// its ky component's enabled scopes, and only once its first prompt is
// saved; a listing shows it about a minute later.
const messagingListingNote = "Peers can list this session only while directory is inside an enabled scope of the Edge's ky component, and only after its first prompt is saved; it then appears in listings within about a minute. Until then peers cannot find it by name or listing. Outside every scope, this session's own messaging calls are refused with an error naming this directory and the enabled scopes"

// uncertainSend is the outcome table's step for a request whose admission is
// unknown. A model that offered a resend after one such reply would have
// made a second request that could deliver twice.
const uncertainSend = "the message may still arrive. Do not resend it and do not offer or suggest a resend, even manually: a new send is a new request and could deliver twice. Tell the person it is not confirmed yet and that inspect_message with this request shows its progress"

// admissionState is the Hub admission state an Edge view reports, or "".
func admissionState(view json.RawMessage) string {
	return portView(view).Admission.State
}

func admissionReason(view json.RawMessage) string {
	return portView(view).Admission.Reason
}

// portViewFields are the parts of an Edge message view Ky reads.
type portViewFields struct {
	Admission struct {
		State  string `json:"state"`
		Reason string `json:"reason"`
	} `json:"admission"`
	Delivery struct {
		State string `json:"state"`
	} `json:"delivery"`
}

func portView(view json.RawMessage) portViewFields {
	var v portViewFields
	_ = json.Unmarshal(view, &v)
	return v
}

// PortSendStatus is the sender's one line for the newest port send or reply
// in records: Hub admission, native delivery as the retained inspect
// evidence last showed it, and whether a reply linked through
// in_reply_to.local_request is in history. It reads only records, so it
// never inspects or sends; it is empty when nothing was sent.
func PortSendStatus(records []Record) string {
	latest := map[PortRequestRef]PortSend{}
	var newest PortRequestRef
	replied := map[PortRequestRef]bool{}
	for _, r := range records {
		switch r.Kind {
		case "port_send":
			var s PortSend
			if json.Unmarshal(r.Data, &s) != nil {
				continue
			}
			if _, seen := latest[s.Request]; !seen {
				newest = s.Request
			}
			latest[s.Request] = s
		case "incoming_message":
			var c Command
			if json.Unmarshal(r.Data, &c) == nil && c.Integration != nil && c.Integration.InReplyTo != nil && c.Integration.InReplyTo.LocalRequest != nil {
				replied[*c.Integration.InReplyTo.LocalRequest] = true
			}
		}
	}
	s, ok := latest[newest]
	if !ok {
		return ""
	}
	label := "message"
	if s.Kind == "reply" {
		label = "reply"
	}
	// The name's last part, its title or directory, keeps the states on an
	// 80-column row; the full name is in the tool result.
	if name := s.Name[strings.LastIndex(s.Name, "/")+1:]; name != "" {
		label += " to " + name
	}
	view := portView(s.View)
	var parts []string
	switch {
	case refused(s):
		parts = append(parts, "refused, nothing sent")
	case view.Admission.State == "accepted" || replied[s.Request]:
		// A linked reply proves admission even before an inspection shows it.
		parts = append(parts, "admitted")
		switch view.Delivery.State {
		case "pending", "included":
			parts = append(parts, "delivered ("+view.Delivery.State+")")
		case "held":
			parts = append(parts, "held by recipient")
		case "ended":
			parts = append(parts, "not delivered: recipient ended")
		}
	case s.Phase == "intended" || s.Phase == "dispatch_entered":
		parts = append(parts, "sending")
	default:
		parts = append(parts, "admission unknown, don't resend")
	}
	if replied[s.Request] {
		parts = append(parts, "reply received")
	}
	return label + ": " + strings.Join(parts, " · ")
}

func refused(s PortSend) bool { return s.Phase == "refused" || admissionState(s.View) == "refused" }

// settled reports whether a request's outcome is known, so the same
// message again is a deliberate new send rather than a duplicate of one
// that may still take effect.
func settled(s PortSend) bool {
	if s.Phase == "refused" {
		return true
	}
	state := admissionState(s.View)
	return s.Phase == "observed" && state != "" && state != "unknown"
}
