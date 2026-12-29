package harness

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"
)

// Source is declared metadata, not receiver-authenticated authority.
type Source struct {
	Kind       string `json:"kind"`
	Target     Target `json:"target"`
	RunID      string `json:"run_id,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

// MessageReference is the original receiving command key, not a second ID.
type MessageReference struct {
	Target Target `json:"target"`
	Caller string `json:"caller_id"`
	ID     string `json:"command_id"`
}

func reference(c Command) MessageReference { return MessageReference{c.Target, c.Caller, c.ID} }
func validTarget(t Target) bool            { return t.Store != "" && t.Conversation != "" && t.Execution != "" }

func validReference(r MessageReference) bool {
	return validTarget(r.Target) && r.Caller != "" && r.ID != ""
}

// ErrInvalid rejects malformed commands before admission.
var ErrInvalid = errors.New("invalid_command")

// Capabilities advertises only the implemented message binding.
type Capabilities struct {
	MessageProtocol    string   `json:"message_protocol"`
	Timings            []string `json:"timings"`
	IdleActivation     string   `json:"idle_activation"`
	PendingLifetime    string   `json:"pending_lifetime"`
	IntegrationContext string   `json:"integration_context"`
	TitleProtocol      string   `json:"title_protocol"`
	ModelProtocol      string   `json:"model_protocol,omitempty"`
}

// capabilities advertises the implemented native protocols. model_protocol
// appears only when the owner can resolve a switch: without a model source
// every selection refuses, so the owner does not claim the protocol.
func capabilities(modelSwitching bool) Capabilities {
	c := Capabilities{
		MessageProtocol:    "ky-message-v1",
		Timings:            []string{"next_model_boundary", "after_current_run"},
		IdleActivation:     "start_run",
		PendingLifetime:    "execution",
		IntegrationContext: "opaque-v1",
		TitleProtocol:      "ky-title-v1",
	}
	if modelSwitching {
		c.ModelProtocol = "ky-model-v1"
	}
	return c
}

// MessageState adds v2 capabilities to the owner snapshot.
type MessageState struct {
	State
	Capabilities Capabilities `json:"capabilities"`
	// HistoryHead is omitted when unknown; readers then read full history.
	HistoryHead *HistoryHead `json:"history_head,omitempty"`
}

// MessageReceipt separates admission, inclusion, and terminal run evidence.
type MessageReceipt struct {
	Reference MessageReference `json:"reference"`
	Command   Command          `json:"command"`
	Admission struct {
		State    string `json:"state"`
		Sequence int64  `json:"sequence"`
	} `json:"admission"`
	Delivery struct {
		State           string `json:"state"`
		Reason          string `json:"reason,omitempty"`
		Wait            string `json:"wait_for_run_id,omitempty"`
		RunID           string `json:"included_run_id,omitempty"`
		HistorySequence int64  `json:"history_sequence,omitempty"`
		Basis           string `json:"basis,omitempty"`
	} `json:"delivery"`
	Run         *RunEvidence `json:"run,omitempty"`
	Attribution struct {
		Basis string `json:"basis"`
	} `json:"attribution"`
	ReplyRelation string `json:"reply_relation,omitempty"`
	Retention     string `json:"retention"`
}

// RunEvidence describes loop settlement, not task success.
type RunEvidence struct {
	State string `json:"state"`
	RunID string `json:"run_id"`
}

func (e *Engine) messageReceipt(r Receipt) (MessageReceipt, error) {
	v := MessageReceipt{Command: normalize(r.Command), Reference: reference(r.Command)}
	v.Admission.State, v.Admission.Sequence = "accepted", r.Sequence
	v.Delivery.State, v.Delivery.Wait, v.Delivery.RunID, v.Delivery.HistorySequence = r.Delivery, r.Wait, r.RunID, r.HistorySequence
	state := e.State()
	v.Retention = state.Retention
	v.Attribution.Basis = "external_client"
	if r.Source != nil {
		v.Attribution.Basis = "declared_local_client"
	}
	if r.InReplyTo != nil {
		v.ReplyRelation = "declared_unverified"
	}
	if r.Delivery == "pending" {
		v.Delivery.Reason = "awaiting_model_boundary"
		if r.Wait != "" && r.Wait == state.RunID {
			v.Delivery.Reason = "awaiting_run_end"
		}
		if state.HoldReason != "" {
			v.Delivery.Reason = state.HoldReason
		}
	}
	if r.Delivery == "included" {
		v.Delivery.Basis = "native_model_input_history"
		v.Run = &RunEvidence{State: "unknown", RunID: r.RunID}
		if state.RunID == r.RunID && state.Active {
			v.Run.State = "running"
		}
		records, err := e.Store.History(r.Target.Conversation)
		if err != nil {
			return v, err
		}
		for _, record := range records {
			if record.RunID == r.RunID && record.Kind == "run" {
				var outcome RunEvidence
				if json.Unmarshal(record.Data, &outcome) == nil {
					v.Run.State = outcome.State
				}
			}
		}
	}
	return v, nil
}

// endPending runs only while exclusive conversation ownership is held. Included
// history and its receipt commit in one transaction, so pending proves absence.
func (s *Store) endPending(session string) error {
	records, err := s.History(session)
	if err != nil {
		return err
	}
	for _, record := range records {
		if !json.Valid(record.Data) {
			return errors.New("corrupt native history; pending delivery remains unknown")
		}
		if record.Kind == "incoming_message" {
			var command Command
			if err = json.Unmarshal(record.Data, &command); err != nil {
				return err
			}
			receipt, lookupErr := s.Lookup(command.Caller, command.ID)
			if lookupErr != nil {
				return lookupErr
			}
			if receipt.Delivery != "included" {
				return errors.New("inconsistent inclusion evidence; pending delivery remains unknown")
			}
		}
	}
	_, err = s.db.Exec("UPDATE commands SET delivery='not_included_execution_ended' WHERE session=? AND delivery='pending' AND json_extract(command,'$.kind')='message'", session)
	return err
}

// MessageSnapshot is retained communication, not a read acknowledgment.
type MessageSnapshot struct {
	Incoming     []MessageReceipt `json:"incoming"`
	Outgoing     []OutgoingSend   `json:"outgoing"`
	PortOutgoing []PortSend       `json:"port_outgoing,omitempty"`
}

// Messages reads current-conversation communication without scheduling work.
func (e *Engine) Messages() (MessageSnapshot, error) {
	v := MessageSnapshot{Incoming: []MessageReceipt{}, Outgoing: []OutgoingSend{}}
	rows, err := e.Store.db.Query("SELECT caller,id FROM commands WHERE session=? AND json_extract(command,'$.kind')='message' ORDER BY sequence", e.Session.ID)
	if err != nil {
		return v, err
	}
	var refs []MessageReference
	for rows.Next() {
		var r MessageReference
		if err = rows.Scan(&r.Caller, &r.ID); err != nil {
			break
		}
		refs = append(refs, r)
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return v, err
	}
	for _, ref := range refs {
		r, err := e.Store.Lookup(ref.Caller, ref.ID)
		if err != nil {
			return v, err
		}
		item, err := e.messageReceipt(r)
		if err != nil {
			return v, err
		}
		v.Incoming = append(v.Incoming, item)
	}
	records, err := e.Store.History(e.Session.ID)
	if err != nil {
		return v, err
	}
	positions := map[string]int{}
	for _, r := range records {
		if r.Kind == "port_send" {
			var send PortSend
			if err = json.Unmarshal(r.Data, &send); err != nil {
				return v, err
			}
			found := false
			for i := range v.PortOutgoing {
				if v.PortOutgoing[i].Request == send.Request {
					v.PortOutgoing[i] = send
					found = true
					break
				}
			}
			if !found {
				v.PortOutgoing = append(v.PortOutgoing, send)
			}
		}
		if r.Kind != "outgoing_send" {
			continue
		}
		var send OutgoingSend
		if err = json.Unmarshal(r.Data, &send); err != nil {
			return v, err
		}
		key := send.Command.ID
		if index, ok := positions[key]; ok {
			v.Outgoing[index] = send
		} else {
			positions[key] = len(v.Outgoing)
			v.Outgoing = append(v.Outgoing, send)
		}
	}
	return v, nil
}

// Recipient pins a qualified execution; the socket alone is never identity.
type Recipient struct {
	Target       Target       `json:"target"`
	Socket       string       `json:"socket"`
	Directory    string       `json:"directory,omitempty"`
	Capabilities Capabilities `json:"capabilities"`
}

func nativeRequest(ctx context.Context, socket, method, path string, input, output any) (int, error) {
	var body bytes.Buffer
	if input != nil {
		if err := json.NewEncoder(&body).Encode(input); err != nil {
			return 0, err
		}
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	req, err := http.NewRequestWithContext(ctx, method, "http://native"+path, &body)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	decoder := json.NewDecoder(resp.Body)
	if resp.StatusCode != http.StatusOK {
		var body struct {
			Error string `json:"error"`
		}
		var extra any
		if decoder.Decode(&body) != nil || decoder.Decode(&extra) != io.EOF {
			body.Error = ""
		}
		return resp.StatusCode, &nativeFailure{status: resp.StatusCode, code: body.Error}
	}
	err = decoder.Decode(output)
	if err == nil {
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			err = errors.New("malformed native response")
		}
	}
	return resp.StatusCode, err
}

type nativeFailure struct {
	status int
	code   string
}

func (e *nativeFailure) Error() string { return fmt.Sprintf("native HTTP %d (%s)", e.status, e.code) }

func verifyRecipient(ctx context.Context, r Recipient) (Capabilities, error) {
	var live MessageState
	_, err := nativeRequest(ctx, r.Socket, "GET", "/v2/state", nil, &live)
	if err != nil {
		return Capabilities{}, err
	}
	if live.Target != r.Target {
		return Capabilities{}, ErrTarget
	}
	if live.Capabilities.MessageProtocol != "ky-message-v1" || live.Capabilities.IdleActivation != "start_run" || live.Capabilities.PendingLifetime != "execution" {
		return Capabilities{}, errors.New("unsupported_delivery")
	}
	return live.Capabilities, nil
}

// ListRecipients reads live descriptors without launching or resuming owners.
// A descriptor whose own socket refuses the qualification request is provably
// abandoned - Listen publishes only after listening - so its pair is pruned
// under the sweep's rule rather than re-probed by every later reader.
func ListRecipients(ctx context.Context, directory string) ([]Recipient, error) {
	files, err := filepath.Glob(filepath.Join(directory, "*.json"))
	if err != nil {
		return nil, err
	}
	items := []Recipient{}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var descriptor struct {
			Protocols []string `json:"protocols"`
			Socket    string   `json:"socket"`
			State     State    `json:"initial_state"`
		}
		if json.Unmarshal(b, &descriptor) != nil {
			continue
		}
		supported := false
		for _, p := range descriptor.Protocols {
			supported = supported || p == "ky-local-v2"
		}
		if !supported {
			continue
		}
		r := Recipient{Target: descriptor.State.Target, Socket: descriptor.Socket, Directory: descriptor.State.Session.Directory, Capabilities: capabilities(true)}
		live, err := verifyRecipient(ctx, r)
		switch {
		case err == nil:
			r.Capabilities = live
			items = append(items, r)
		case staleDial(err):
			// Reuse the maintenance/startup rule, including the final identity
			// checks. A refused qualification alone is not deletion authority.
			if root, err := os.Lstat(directory); err == nil && root.IsDir() {
				_, _ = removeStaleDiscovery(ctx, file, nameDescriptor, root, time.Now())
			}
		}
	}
	return items, nil
}

// OutgoingSend journals intent and dispatch separately from receiver admission.
type OutgoingSend struct {
	Reference MessageReference `json:"reference"`
	Recipient Recipient        `json:"recipient"`
	Command   Command          `json:"command"`
	Phase     string           `json:"phase"`
	Receipt   *MessageReceipt  `json:"receipt,omitempty"`
	Error     string           `json:"error,omitempty"`
	Binding   string           `json:"binding"`
}

func acceptedReceipt(receipt MessageReceipt, c Command) bool {
	return sameCommand(receipt.Command, c) && receipt.Admission.State == "accepted" && receipt.Admission.Sequence > 0
}

func (e *Engine) inspectSend(ctx context.Context, send OutgoingSend) OutgoingSend {
	var receipt MessageReceipt
	path := "/v2/receipt?caller_id=" + url.QueryEscape(send.Command.Caller) + "&command_id=" + url.QueryEscape(send.Command.ID)
	_, err := nativeRequest(ctx, send.Recipient.Socket, "GET", path, nil, &receipt)
	if err != nil {
		// Recovery may read the same retained store/conversation through a new
		// owner, but never submits the old command to that replacement execution.
		recipients, discoveryErr := ListRecipients(ctx, e.DiscoveryDirectory)
		if discoveryErr == nil {
			for _, r := range recipients {
				if r.Target.Store == send.Command.Target.Store && r.Target.Conversation == send.Command.Target.Conversation && r.Socket != send.Recipient.Socket {
					_, err = nativeRequest(ctx, r.Socket, "GET", path, nil, &receipt)
					break
				}
			}
		}
	}
	if err == nil && acceptedReceipt(receipt, send.Command) && (send.Receipt == nil || send.Receipt.Delivery.State != "included" || receipt.Delivery.State == "included") {
		send.Receipt, send.Phase, send.Error = &receipt, "admitted", ""
	} else if err != nil {
		send.Error = "refresh unavailable; original dispatch outcome remains unchanged: " + err.Error()
	} else {
		send.Error = "invalid or regressing refresh; retained evidence unchanged"
	}
	return send
}

func (e *Engine) runTool(ctx context.Context, run string, call ToolCall, output func(string)) (string, error) {
	name := call.Function.Name
	if tool, ok := e.extraTools[name]; ok {
		var arguments map[string]json.RawMessage
		if json.Unmarshal([]byte(call.Function.Arguments), &arguments) != nil || arguments == nil {
			return "", ErrInvalid
		}
		return tool.Run(ctx, e.Session.Directory, run, call)
	}
	if name == "read_history" {
		return e.readHistory(call.Function.Arguments)
	}
	if name == "whoami" {
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(call.Function.Arguments), &fields) != nil || fields == nil || len(fields) != 0 {
			return "", ErrInvalid
		}
		backend := "standalone"
		if e.MessagingPort != "" {
			backend = "port"
		}
		// The title is mutable native metadata: another client renames this
		// conversation under the engine lock, so it is read from a snapshot
		// rather than the engine field, and never as a half-applied value.
		title := e.State().Session.Title.Value
		identity := map[string]any{
			"target": e.Target, "backend": backend, "run_id": run,
			"tool_call_id": call.ID, "provider": e.Session.Provider, "model": e.Session.Model,
			"title": title, "ephemeral": e.Store.Ephemeral, "executable": e.Executable, "resume_command": e.ResumeCommand(),
			// Which socket and which build answer, so a dev build and the
			// installed one are told apart without reading /proc.
			"messaging_port": e.MessagingPort, "build": buildInfo(),
		}
		if e.MessagingPort != "" {
			// A session outside its Edge's scopes, or one that has not had a
			// prompt yet, is missing from peers' listings without a warning.
			identity["directory"] = e.Session.Directory
			identity["messaging_listing"] = messagingListingNote
		}
		return string(mustJSON(identity)), nil
	}
	if name == "set_title" {
		return e.setTitleTool(run, call)
	}
	if name != "list_recipients" && name != "describe_recipient" && name != "send_message" && name != "inspect_message" && name != "reply" {
		return RunTool(ctx, e.Session.Directory, call, output)
	}
	if e.MessagingPort != "" {
		return e.portTool(ctx, run, call)
	}
	var args struct {
		To        Recipient        `json:"to"`
		Text      string           `json:"text"`
		When      string           `json:"when"`
		Reference MessageReference `json:"reference"`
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
	if err := json.Unmarshal([]byte(call.Function.Arguments), &fields); err != nil || fields == nil {
		return "", ErrInvalid
	}
	allowed := map[string]bool{}
	switch name {
	case "send_message":
		allowed = map[string]bool{"to": true, "text": true, "when": true}
	case "reply":
		allowed = map[string]bool{"reference": true, "text": true, "when": true}
	case "inspect_message":
		allowed = map[string]bool{"reference": true}
	}
	for key, value := range fields {
		if !allowed[key] || string(value) == "null" {
			return "", ErrInvalid
		}
	}
	encode := func(v any, err error) (string, error) {
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(v)
		return string(b), err
	}
	if name == "list_recipients" {
		recipients, err := ListRecipients(ctx, e.DiscoveryDirectory)
		items := make([]struct {
			Recipient
			IsSelf bool `json:"is_self"`
		}, len(recipients))
		for i := range recipients {
			items[i].Recipient = recipients[i]
			items[i].IsSelf = recipients[i].Target == e.Target
		}
		return encode(items, err)
	}
	snapshot, err := e.Messages()
	if err != nil {
		return "", err
	}
	if name == "inspect_message" {
		if !validReference(args.Reference) {
			return "", ErrInvalid
		}
		for _, send := range snapshot.Outgoing {
			if send.Reference == args.Reference {
				send = e.inspectSend(ctx, send)
				return encode(send, e.Store.Append(e.Session.ID, run, "outgoing_send", send))
			}
		}
		for _, incoming := range snapshot.Incoming {
			if reference(incoming.Command) == args.Reference {
				return encode(incoming, nil)
			}
		}
		return "", sql.ErrNoRows
	}
	// Once dispatch may have begun, a recorded call can only inspect. A
	// positively pre-dispatch failure can continue the same original intent.
	for _, send := range snapshot.Outgoing {
		if send.Command.Source != nil && send.Command.Source.RunID == run && send.Command.Source.ToolCallID == call.ID {
			if send.Phase == "intended" || send.Phase == "refused_before_dispatch" {
				return e.dispatchSend(ctx, run, send)
			}
			return encode(e.inspectSend(ctx, send), nil)
		}
	}
	var relation *MessageReference
	if name == "reply" {
		var source *Source
		for _, incoming := range snapshot.Incoming {
			if reference(incoming.Command) == args.Reference {
				source = incoming.Command.Source
				break
			}
		}
		if source == nil || !validTarget(source.Target) {
			return "", errors.New("incoming message has no usable source target")
		}
		recipients, err := ListRecipients(ctx, e.DiscoveryDirectory)
		if err != nil {
			return "", err
		}
		found := false
		for _, r := range recipients {
			if r.Target == source.Target {
				args.To = r
				found = true
				break
			}
		}
		if !found {
			return "", ErrTarget
		}
		relation = &args.Reference
	}
	c := normalize(Command{Caller: "ky:" + e.Target.Store + ":" + e.Target.Conversation, ID: ID(), Target: args.To.Target, Kind: "message", Text: args.Text, When: args.When, Source: &Source{Kind: "ky_agent", Target: e.Target, RunID: run, ToolCallID: call.ID}, InReplyTo: relation})
	if !validTarget(c.Target) || args.To.Socket == "" || strings.TrimSpace(c.Text) == "" || (c.When != "next_model_boundary" && c.When != "after_current_run") {
		return "", ErrInvalid
	}
	send := OutgoingSend{Reference: reference(c), Recipient: args.To, Command: c, Phase: "intended", Binding: "native_runtime_tool_context"}
	if err = e.Store.Append(e.Session.ID, run, "outgoing_send", send); err != nil {
		return "", err
	}
	return e.dispatchSend(ctx, run, send)
}

func (e *Engine) dispatchSend(ctx context.Context, run string, send OutgoingSend) (string, error) {
	save := func() error { return e.Store.Append(e.Session.ID, run, "outgoing_send", send) }
	result := func(err error) (string, error) { return string(mustJSON(send)), err }
	live, err := verifyRecipient(ctx, send.Recipient)
	if err != nil {
		send.Phase, send.Error = "refused_before_dispatch", err.Error()
		return result(save())
	}
	supported := false
	for _, timing := range live.Timings {
		supported = supported || timing == send.Command.When
	}
	if !supported {
		send.Phase, send.Error = "refused_before_dispatch", "unsupported_delivery"
		return result(save())
	}
	send.Phase = "dispatch_entered"
	if err = save(); err != nil {
		return result(err)
	}
	var receipt MessageReceipt
	_, err = nativeRequest(ctx, send.Recipient.Socket, "POST", "/v2/commands", send.Command, &receipt)
	if err == nil && acceptedReceipt(receipt, send.Command) {
		send.Phase, send.Receipt = "admitted", &receipt
	} else {
		send.Phase, send.Error = "uncertain", "admission response unavailable or invalid; inspect original reference, do not resend"
		var refusal *nativeFailure
		if errors.As(err, &refusal) {
			if (refusal.status == 400 && refusal.code == "invalid_command") || (refusal.status == 409 && refusal.code == "stale_or_wrong_target") || (refusal.status == 422 && refusal.code == "unsupported_delivery") {
				send.Phase, send.Error = "refused", refusal.code
			}
			if refusal.status == 409 && refusal.code == "command_conflict" {
				send.Phase, send.Error = "conflict", "inspect original key; conflicting command already exists"
			}
		}
	}
	if err = save(); err != nil {
		return "original send reference: " + string(mustJSON(send.Reference)), fmt.Errorf("send may have taken effect; capture failed: %w", err)
	}
	return result(nil)
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// buildInfo is this binary's module version and VCS revision, when known.
func buildInfo() map[string]string {
	build := map[string]string{}
	if info, ok := debug.ReadBuildInfo(); ok {
		build["version"] = info.Main.Version
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" || setting.Key == "vcs.modified" {
				build[setting.Key] = setting.Value
			}
		}
	}
	return build
}
