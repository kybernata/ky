package tui

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kybernata/ky/internal/harness"
)

// toolCall is one displayed call with its recorded evidence. Outcome stays
// empty when no structured tool_outcome record exists (older or interrupted
// history), which the view renders as unknown rather than guessing from text.
type toolCall struct {
	run, id   string
	name      string
	args      string
	outcome   string
	result    string
	hasResult bool
	started   bool
	seq       int64
	group     *toolGroup
}

func (c *toolCall) key() string {
	if c.id != "" {
		return c.run + "|" + c.id
	}
	return c.run + "|seq" + strconv.FormatInt(c.seq, 10)
}

// thinkingSpan is one recorded reasoning span attached to a tool group as a
// group member: it collapses into the group summary, renders as its own row
// when the group is open, and expands its full text on click. Spans that lead
// to no tool batch at all stay standalone members of the block list instead,
// so a thinking-only turn still shows.
type thinkingSpan struct {
	key   string
	text  string
	seq   int64
	group *toolGroup
}

// toolGroup is a run of consecutive tool activity; prose records end it.
// Tools and thinking spans each keep their recorded order; rendering merges
// them by sequence so a span sits directly before the batch it led to.
type toolGroup struct {
	key    string
	seq    int64
	tools  []*toolCall
	thinks []*thinkingSpan // reasoning display
}

// groupMember is one display row inside an open group: a tool call or a
// thinking span.
type groupMember struct {
	tool *toolCall
	span *thinkingSpan // reasoning display
}

// members merges the group's tools and thinking spans by recorded sequence.
// Equal sequences put the span first: a message's reasoning precedes the
// calls it announced.
func (g *toolGroup) members() []groupMember { // reasoning display
	out := make([]groupMember, 0, len(g.tools)+len(g.thinks))
	ti, si := 0, 0
	for ti < len(g.tools) || si < len(g.thinks) {
		switch {
		case si >= len(g.thinks):
			out = append(out, groupMember{tool: g.tools[ti]})
			ti++
		case ti >= len(g.tools):
			out = append(out, groupMember{span: g.thinks[si]}) // reasoning display
			si++                                               // reasoning display
		case g.tools[ti].seq < g.thinks[si].seq: // reasoning display
			out = append(out, groupMember{tool: g.tools[ti]}) // reasoning display
			ti++                                              // reasoning display
		default: // reasoning display
			out = append(out, groupMember{span: g.thinks[si]}) // reasoning display
			si++                                               // reasoning display
		}
	}
	return out
}

type blockKind int

const (
	blockUser blockKind = iota
	blockAssistant
	blockPeer
	blockPartial
	blockNotice
	blockCompaction
	blockGroup
	// blockRunTiming is one run's recorded wall-clock span, shown in history
	// at the point the run ended so a conversation reports its own pacing.
	blockRunTiming
	// blockCompactionReport is one recorded maintenance failure, shown in
	// history the way a run's outcome is: the durable compaction_error record
	// keeps it readable after the status row that reported it has closed.
	blockCompactionReport
)

type block struct {
	kind   blockKind
	text   string
	caller string
	seq    int64
	group  *toolGroup
	think  *thinkingSpan // reasoning display
	// facts carries a record's own timing for kinds that phrase it at display
	// time; nil means the record never stated a span.
	facts *runFacts
}

// disclosable reports whether a history block keeps recorded content behind an
// opening: a summary fold holds its stored detail, a maintenance report holds the
// provider's error text. One predicate drives the whole contract — whether the
// row is a navigation target, whether the arrow keys and Enter expand or collapse
// it, and whether the hint row offers those keys — so a disclosure cannot be
// reachable by mouse yet invisible to the keyboard. A run's timing row is not
// disclosable: everything it knows is already on its line.
func (b *block) disclosable() bool {
	if b == nil {
		return false
	}
	switch b.kind {
	case blockCompaction, blockCompactionReport:
		return b.text != ""
	}
	return false
}

type document struct {
	blocks []block
	calls  map[string]*toolCall
	groups []*toolGroup
}

// runFacts is decoded record timing, kept as recorded facts with no display
// opinion attached. The span is always known when facts exist; a record
// without a usable elapsed_ms (older history, or a process killed before
// writing it) yields no facts rather than a zero. ended stays optional, since
// the record may predate that key or omit it. Work runs and maintenance
// attempts both record a span, and each display surface words its own.
type runFacts struct {
	ended   time.Time
	elapsed time.Duration
}

// shortID keeps an identifier identifiable rather than readable: eight
// characters tells one compaction from the next in a fold head, and the full
// value stays available inside the fold.
func shortID(id string) string {
	if r := []rune(id); len(r) > 8 {
		return string(r[:8])
	}
	return id
}

// timingFacts reads one record's elapsed_ms and end timestamp, applying the
// unknown-is-not-zero rule the run and maintenance display rows both depend on.
func timingFacts(elapsed *int64, ended string) *runFacts {
	if elapsed == nil || *elapsed < 0 {
		return nil
	}
	facts := &runFacts{elapsed: time.Duration(*elapsed) * time.Millisecond}
	if at, err := time.Parse(time.RFC3339, ended); err == nil {
		facts.ended = at
	}
	return facts
}

// buildDocument converts immutable records into display blocks in stored
// order. Assistant tool calls are announced into a group as soon as their
// message record arrives, so calls that never reached tool_start remain
// inspectable as unresolved rather than disappearing. Only visible prose
// ends a group; metadata-only assistant messages let consecutive tool
// batches share one group.
func buildDocument(records []harness.Record) *document {
	d := &document{calls: map[string]*toolCall{}}
	var current *toolGroup
	var promptHash string

	getCall := func(run, id string, seq int64) *toolCall {
		if id == "" {
			id = "seq" + strconv.FormatInt(seq, 10)
		}
		k := run + "|" + id
		if c, ok := d.calls[k]; ok {
			return c
		}
		c := &toolCall{run: run, id: id, seq: seq}
		d.calls[k] = c
		return c
	}
	ensureGroup := func(seq int64) *toolGroup {
		if current != nil {
			return current
		}
		g := &toolGroup{seq: seq, key: "g" + strconv.FormatInt(seq, 10)}
		current = g
		d.groups = append(d.groups, g)
		d.blocks = append(d.blocks, block{kind: blockGroup, group: g})
		return g
	}
	// announce materializes calls the model announced, in order, into the
	// open group or a new one. Announced calls carry no outcome evidence, so
	// they render as unknown until dispatch and result records arrive.
	announce := func(run string, calls []harness.ToolCall, seq int64) {
		if len(calls) == 0 {
			return
		}
		g := ensureGroup(seq)
		for _, tc := range calls {
			c := getCall(run, tc.ID, seq)
			if c.group == nil {
				c.name = tc.Function.Name
				c.args = tc.Function.Arguments
				c.group = g
				g.tools = append(g.tools, c)
			}
		}
	}
	addTool := func(c *toolCall, seq int64) {
		if c.group == nil {
			g := ensureGroup(seq)
			c.group = g
			g.tools = append(g.tools, c)
		}
	}
	boundary := func() { current = nil }

	for i := 0; i < len(records); i++ {
		r := records[i]
		switch r.Kind {
		case "input_transform":
			var input harness.InputTransform
			if json.Unmarshal(r.Data, &input) == nil && input.Notice() != "" {
				boundary()
				d.blocks = append(d.blocks, block{kind: blockNotice, text: input.Notice(), seq: r.Sequence})
				if input.Error != "" {
					d.blocks = append(d.blocks, block{kind: blockUser, text: input.Original, seq: r.Sequence})
				}
			}
		case "prompt":
			var p struct {
				Hash            string `json:"hash"`
				CompositionHash string `json:"composition_hash"`
			}
			if err := json.Unmarshal(r.Data, &p); err != nil || p.Hash == "" {
				continue
			}
			hash := p.CompositionHash
			if hash == "" {
				hash = p.Hash
			}
			if promptHash != "" && hash != promptHash {
				boundary()
				d.blocks = append(d.blocks, block{kind: blockNotice, text: "Instructions changed for this run", seq: r.Sequence})
			}
			promptHash = hash
		case "message":
			var m harness.Message
			if err := json.Unmarshal(r.Data, &m); err != nil {
				continue
			}
			switch m.Role {
			case "user":
				boundary()
				text, caller := strings.TrimPrefix(m.Content, harness.MidRunPrefix), ""
				if strings.HasPrefix(text, harness.PeerEnvelopePrefix) && i+1 < len(records) && records[i+1].Kind == "incoming_message" {
					var c harness.Command
					if err := json.Unmarshal(records[i+1].Data, &c); err == nil {
						text, caller = c.Text, c.Caller
						d.blocks = append(d.blocks, block{kind: blockPeer, text: text, caller: caller, seq: r.Sequence})
						continue
					}
				}
				d.blocks = append(d.blocks, block{kind: blockUser, text: text, seq: r.Sequence})
			case "assistant":
				// reasoning display: a span that led to a tool batch joins
				// that batch's group and collapses into its summary; one that
				// led to prose or nothing stays a standalone folded row.
				span := d.newThinkingSpan(r.RunID, m.ReasoningContent, r.Sequence)
				if span != nil && len(m.ToolCalls) == 0 {
					d.blocks = append(d.blocks, block{kind: blockReasoning, text: span.text, seq: span.seq, think: span})
					span = nil
				}
				if strings.TrimSpace(plain(m.Content)) != "" {
					boundary()
					d.blocks = append(d.blocks, block{kind: blockAssistant, text: m.Content, seq: r.Sequence})
				}
				if span != nil {
					d.attachThinking(ensureGroup(r.Sequence), span)
				}
				announce(r.RunID, m.ToolCalls, r.Sequence)
			case "tool":
				c := getCall(r.RunID, m.ToolCallID, r.Sequence)
				c.result = m.Content
				c.hasResult = true
				addTool(c, r.Sequence)
			}
		case "tool_start":
			var call harness.ToolCall
			if err := json.Unmarshal(r.Data, &call); err != nil {
				continue
			}
			c := getCall(r.RunID, call.ID, r.Sequence)
			c.name = call.Function.Name
			if call.Function.Arguments != "" {
				c.args = call.Function.Arguments
			}
			c.started = true
			if c.seq == 0 || r.Sequence < c.seq {
				c.seq = r.Sequence
			}
			addTool(c, r.Sequence)
		case "tool_outcome":
			var o harness.ToolOutcome
			if err := json.Unmarshal(r.Data, &o); err != nil {
				continue
			}
			if c, ok := d.calls[r.RunID+"|"+o.CallID]; ok {
				c.outcome = o.Outcome
			}
		case "partial":
			boundary()
			var m harness.Message
			if err := json.Unmarshal(r.Data, &m); err != nil {
				continue
			}
			d.blocks = append(d.blocks, block{kind: blockPartial, text: m.Content})
		case "compaction":
			boundary()
			var c struct {
				ID             string `json:"id"`
				CoveredThrough int64  `json:"covered_through"`
				FirstRetained  int64  `json:"first_retained"`
				Summary        string `json:"summary"`
				Reason         string `json:"reason"`
				Provider       string `json:"provider"`
				Model          string `json:"model"`
				API            string `json:"api"`
				Created        string `json:"created"`
				ElapsedMS      *int64 `json:"elapsed_ms"`
			}
			text := "Compaction record (unrecognized data; originals remain in history)\n" + string(r.Data)
			if err := json.Unmarshal(r.Data, &c); err == nil {
				// One row, clickable: the attempt's span is the fold's head, with
				// a short identity so consecutive compactions can be told apart
				// without expanding. A record that never stated a span keeps the
				// identity-led head it has always had, full ID and all.
				head := "Compaction summary · " + c.ID
				identity := ""
				if facts := timingFacts(c.ElapsedMS, c.Created); facts != nil {
					head = phraseCompactionTiming(*facts) + " · " + shortID(c.ID)
					identity = "ID: " + c.ID + "\n"
				}
				// Who answered, as far as the record knows it: a named provider and
				// the transport that reached it are recorded per attempt, so the
				// summary says which gateway produced it. A record predating either
				// key names its model alone rather than showing an empty field.
				answered := "Model: " + c.Model
				if c.Provider != "" {
					answered = "Provider: " + c.Provider + " · " + answered
				}
				if c.API != "" {
					answered += " · API: " + c.API
				}
				text = fmt.Sprintf("%s\n%sModel context: summarized originals through record %d; first retained original record %d.\nOriginal history remains readable in this view.\nReason: %s · %s\n\n%s", head, identity, c.CoveredThrough, c.FirstRetained, c.Reason, answered, c.Summary)
			}
			d.blocks = append(d.blocks, block{kind: blockCompaction, text: text, seq: r.Sequence})
		case "compaction_error":
			// The record carries two facts: the error text, and how long the
			// attempt ran before it. Marking and phrasing are the display
			// layer's, not this one's.
			var e struct {
				Error     string `json:"error"`
				Created   string `json:"created"`
				ElapsedMS *int64 `json:"elapsed_ms"`
			}
			if err := json.Unmarshal(r.Data, &e); err != nil || e.Error == "" {
				continue
			}
			// Only idle maintenance ran as its own pass without a run record to
			// speak for it. A failure inside a work run is reported by that
			// run's own record, and must not produce a second row.
			if r.RunID != "" {
				continue
			}
			boundary()
			d.blocks = append(d.blocks, block{kind: blockCompactionReport, text: e.Error, seq: r.Sequence, facts: timingFacts(e.ElapsedMS, e.Created)})
		case "run":
			var outcome struct {
				State     string `json:"state"`
				Error     string `json:"error"`
				Ended     string `json:"ended"`
				ElapsedMS *int64 `json:"elapsed_ms"`
			}
			if err := json.Unmarshal(r.Data, &outcome); err != nil {
				continue
			}
			// Timing is optional and must never gate the rest of this case: a
			// run record from before it was stored still has an outcome to show.
			// A missing or negative span leaves the timing row out entirely
			// rather than reading it as zero. Each run record phrases its own
			// span, so history shows how long every part of the conversation
			// took, and no run ever stands in for another's figure.
			if facts := timingFacts(outcome.ElapsedMS, outcome.Ended); facts != nil {
				boundary()
				d.blocks = append(d.blocks, block{kind: blockRunTiming, text: phraseRunTiming(*facts), seq: r.Sequence})
			}
			if outcome.State != "failed_or_interrupted" {
				continue
			}
			boundary()
			d.blocks = append(d.blocks, block{kind: blockNotice, text: "run error: " + outcome.Error})
		}
	}
	return d
}
