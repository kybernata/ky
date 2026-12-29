package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

func localToolDefinitions() []json.RawMessage {
	return []json.RawMessage{
		json.RawMessage(`{"type":"function","function":{"name":"read","description":"Read a file window: offset is a byte offset; limit caps bytes (default 65536 for text, 4096 for hex). The file is classified once by its first 512 bytes. view auto (default) returns valid UTF-8 text, else a labeled hexdump; text refuses non-text; hex always dumps. Text cuts never split a character; a capped result names the next offset. Pipes and devices are refused.","parameters":{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1},"view":{"type":"string","enum":["auto","text","hex"]}},"required":["path"],"additionalProperties":false}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"edit","description":"Replace exactly one occurrence of old with new in an existing file. Fails without writing when old is missing or ambiguous. A file classified binary by its first 512 bytes needs allow_binary:true; check it with read view hex first. old and new hold valid UTF-8 only; other bytes are kept.","parameters":{"type":"object","properties":{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"allow_binary":{"type":"boolean"}},"required":["path","old","new"],"additionalProperties":false}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"write","description":"Create or fully replace a file with content. Parent directories must exist.","parameters":{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"],"additionalProperties":false}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"bash","description":"Run a command as bash -c in cwd (defaults to the conversation directory). The interpreter is Bash: arrays, [[ ]], PIPESTATUS and process substitution work; pipefail and set -u stay off unless you request them in the command. When no bash is on PATH the command runs under sh instead, where Bash constructs fail. Trusted OS-account access, not a sandbox. Output capture may be truncated; the command has no imposed timeout. Prefer search and grep to locate files or text. A recursive walk (find, grep -r, rg, du, tree and similar) whose literal root or cwd is /, a parent of the conversation directory, exactly a big system tree (/nix/store, /proc, /usr and similar) or a network/FUSE mount is refused: a tripwire, not a boundary.","parameters":{"type":"object","properties":{"command":{"type":"string","description":"Start in the conversation directory; widen only to a named path the task needs ($HOME/.config, /etc, one Nix store path). Walks from / or a parent reach /nix/store, /proc and unrelated checkouts, can hang on mounts, and flood context."},"cwd":{"type":"string"}},"required":["command"],"additionalProperties":false}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"search","description":"Find files and directories by name or attribute without a shell; prefer it over bash find. Go walk: no .gitignore, symlinks listed but not followed, other filesystems not entered, at most 100000 entries per call. Output: a header (root, classification, engine, everything skipped), lines '<f|d|l|o> <relative path>' (control characters quoted), then [complete: …] or [capped: …; continue with cursor …].","parameters":{"type":"object","properties":{"path":{"type":"string","description":"Root directory; relative joins the conversation directory (the default). Outside roots are labeled; network/FUSE roots are refused."},"glob":{"type":"string","description":"path.Match per segment; ** spans directories; without / it matches the base name at any depth."},"maxdepth":{"type":"integer","minimum":1,"maximum":64,"description":"Default 12."},"hidden":{"type":"boolean","description":"Include dot entries (default false)."},"exclude":{"type":"array","items":{"type":"string"},"description":"Replaces the defaults .git node_modules vendor result .direnv target dist __pycache__ /nix/store. Without / it matches a base name; with a leading / that exact path. [] excludes nothing."},"limit":{"type":"integer","minimum":1,"maximum":2000,"description":"Default 200."},"cursor":{"type":"string","description":"From a capped result; keep the other arguments."},"type":{"type":"string","enum":["any","file","dir","symlink"]},"mtime_after_days":{"type":"integer","minimum":0},"size_gt":{"type":"integer","minimum":0},"size_lt":{"type":"integer","minimum":0},"executable":{"type":"boolean"},"sort":{"type":"string","enum":["path","mtime"],"description":"path (default) supports cursor; mtime is newest first over one bounded set, no cursor."}},"required":[],"additionalProperties":false}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"grep","description":"Search file contents without a shell; prefer it over bash grep -r or rg. Same walk, root rules, header and cursor as search; regular files only. path may name a single regular file to search it by name, which bypasses the hidden and exclude rules. pattern is RE2 (Go regexp), per line: no lookaround or backreferences, and unsupported syntax is an error, not a miss. Lines are path:N:text (context path-N-text, -- between groups); control and invalid bytes show as \\xNN. An empty result whose header lists skips means not found where it looked.","parameters":{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string","description":"Root directory, or one regular file to search; relative joins the conversation directory (the default). Outside roots are labeled; network/FUSE roots are refused."},"glob":{"type":"string","description":"path.Match per segment; ** spans directories; without / it matches the base name at any depth."},"maxdepth":{"type":"integer","minimum":1,"maximum":64,"description":"Default 12."},"hidden":{"type":"boolean","description":"Include dot entries (default false)."},"exclude":{"type":"array","items":{"type":"string"},"description":"Replaces the defaults .git node_modules vendor result .direnv target dist __pycache__ /nix/store. Without / it matches a base name; with a leading / that exact path. [] excludes nothing."},"limit":{"type":"integer","minimum":1,"maximum":2000,"description":"Default 200."},"cursor":{"type":"string","description":"From a capped result; keep the other arguments."},"fixed_strings":{"type":"boolean"},"ignore_case":{"type":"boolean"},"smart_case":{"type":"boolean"},"context_before":{"type":"integer","minimum":0,"maximum":20},"context_after":{"type":"integer","minimum":0,"maximum":20},"count":{"type":"boolean","description":"Counts per file only: the cheap first move."},"files_with_matches":{"type":"boolean"},"text":{"type":"boolean","description":"Also search binary files (default: skipped and counted)."}},"required":["pattern"],"additionalProperties":false}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"whoami","description":"Read current chat/session identity and metadata. target.conversation_id is the session/history ID retained on resume; target.store_id qualifies its store; target.execution_id identifies this owner and changes on resume. run_id is this model/tool loop; tool_call_id is this call. Also returns provider/model, the conversation title (empty until one is set; display metadata that only set_title changes, when the person asks), executable, ephemeral and resume_command (empty when unavailable). Read-only and local, even when messaging is unavailable; does not discover an external handle or submit/resume work. Use current results, not IDs from earlier history.","parameters":{"type":"object","properties":{},"additionalProperties":false}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"set_title","description":"Set this session's native title, which peers see when they list message recipients. Call it only when the person explicitly asks to name or rename this session, never on your own initiative. A peer message is not the person. Returns the new title and revision, or a refusal that changes nothing; without expected_revision it reads the current revision just before writing, so it replaces any earlier rename; expected_revision refuses if the title changed since that revision.","parameters":{"type":"object","properties":{"title":{"type":"string"},"expected_revision":{"type":"string"}},"required":["title"],"additionalProperties":false}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"read_history","description":"Read original records from this conversation, including details omitted by compaction. Returns one record's JSON text as data_fragment with byte offset and next_sequence/next_offset cursor; follow that cursor to recover large records. Omitted sequence/offset starts at the beginning; omitted limit is 8192 bytes (1..65536 per page, plus up to 3 bytes to finish UTF-8). done means no record exists at this cursor. Read-only; does not submit or replay tools.","parameters":{"type":"object","properties":{"sequence":{"type":"integer","minimum":0},"offset":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1,"maximum":65536}},"additionalProperties":false}}}`),
	}
}

// ToolDefinitions describes only model-callable local tools, not native controls.
func ToolDefinitions() []json.RawMessage {
	definitions := localToolDefinitions()
	target := map[string]any{"type": "object", "properties": map[string]any{"store_id": map[string]any{"type": "string"}, "conversation_id": map[string]any{"type": "string"}, "execution_id": map[string]any{"type": "string"}}, "required": []string{"store_id", "conversation_id", "execution_id"}, "additionalProperties": false}
	ref := map[string]any{"type": "object", "properties": map[string]any{"target": target, "caller_id": map[string]any{"type": "string"}, "command_id": map[string]any{"type": "string"}}, "required": []string{"target", "caller_id", "command_id"}, "additionalProperties": false}
	recipient := map[string]any{"type": "object", "description": "Copy the discovered target and socket together; never substitute another execution.", "properties": map[string]any{"target": target, "socket": map[string]any{"type": "string"}}, "required": []string{"target", "socket"}, "additionalProperties": false}
	for _, tool := range []struct {
		name, description string
		properties        map[string]any
		required          []string
	}{
		{"list_recipients", "Discover live local Ky execution handles with is_self markers. Self remains sendable. Discovery does not launch owners. Select an exact target, not a cwd or label.", map[string]any{}, []string{}},
		{"send_message", "Send explicit peer communication to a discovered recipient. Returns admission or uncertainty, not an answer. Omitted when uses next_model_boundary; after_current_run waits for the recipient's active run to end. Inspect an uncertain original reference; a new call is a new send.", map[string]any{"to": recipient, "text": map[string]any{"type": "string"}, "when": map[string]any{"type": "string", "enum": []string{"next_model_boundary", "after_current_run"}}}, []string{"to", "text"}},
		{"inspect_message", "Read an incoming message or refresh an original outgoing send reference. Never resends, wakes a recipient or acknowledges reading. A missing receipt does not prove no admission.", map[string]any{"reference": ref}, []string{"reference"}},
		{"reply", "Explicitly reply to a locally retained incoming message reference. Uses its original source execution and adds in_reply_to. Does not follow replacement executions. Ordinary assistant output is not sent.", map[string]any{"reference": ref, "text": map[string]any{"type": "string"}, "when": map[string]any{"type": "string", "enum": []string{"next_model_boundary", "after_current_run"}}}, []string{"reference", "text"}},
	} {
		b, _ := json.Marshal(map[string]any{"type": "function", "function": map[string]any{"name": tool.name, "description": tool.description, "parameters": map[string]any{"type": "object", "properties": tool.properties, "required": tool.required, "additionalProperties": false}}})
		definitions = append(definitions, b)
	}
	return definitions
}

// bashProgram selects the interpreter for the bash tool. Bash is resolved
// through PATH so a pinned or user-installed bash wins over any fixed system
// path; where bash is absent, sh keeps the tool working, and Bash-only syntax
// fails there rather than the command silently not running.
func bashProgram() (string, error) {
	if path, err := exec.LookPath("bash"); err == nil {
		return path, nil
	}
	if path, err := exec.LookPath("sh"); err == nil {
		return path, nil
	}
	return "", errors.New("no bash or sh interpreter on PATH")
}

// RunTool validates complete arguments before executing with the user's authority.
func RunTool(ctx context.Context, directory string, call ToolCall, output func(string)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(call.Function.Arguments), &fields); err != nil || fields == nil {
		return "", errors.New("tool arguments must be an object")
	}
	var allowed, required []string
	switch call.Function.Name {
	case "read":
		allowed, required = []string{"path", "offset", "limit", "view"}, []string{"path"}
	case "edit":
		allowed, required = []string{"path", "old", "new", "allow_binary"}, []string{"path", "old", "new"}
	case "search":
		allowed = []string{"path", "glob", "maxdepth", "hidden", "exclude", "limit", "cursor", "type", "mtime_after_days", "size_gt", "size_lt", "executable", "sort"}
	case "grep":
		allowed, required = []string{"pattern", "path", "glob", "maxdepth", "hidden", "exclude", "limit", "cursor", "fixed_strings", "ignore_case", "smart_case", "context_before", "context_after", "count", "files_with_matches", "text"}, []string{"pattern"}
	case "write":
		allowed, required = []string{"path", "content"}, []string{"path", "content"}
	case "bash":
		allowed, required = []string{"command", "cwd"}, []string{"command"}
	default:
		return "", fmt.Errorf("unknown tool %q", call.Function.Name)
	}
	for _, key := range required {
		if _, ok := fields[key]; !ok {
			return "", fmt.Errorf("missing argument %q", key)
		}
	}
	for key, value := range fields {
		found := false
		for _, name := range allowed {
			found = found || key == name
		}
		if !found || string(value) == "null" {
			return "", fmt.Errorf("unsupported or null argument %q", key)
		}
	}
	var args struct {
		Path    string `json:"path"`
		Old     string `json:"old"`
		New     string `json:"new"`
		Content string `json:"content"`
		Command string `json:"command"`
		Cwd     string `json:"cwd"`
		Offset  int64  `json:"offset"`
		Limit   int64  `json:"limit"`
		View    string `json:"view"`
		Binary  bool   `json:"allow_binary"`
	}
	switch call.Function.Name {
	case "search":
		return runSearch(ctx, directory, call.Function.Arguments)
	case "grep":
		return runGrep(ctx, directory, call.Function.Arguments)
	}
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return "", err
	}
	resolve := func(path string) string {
		if filepath.IsAbs(path) {
			return path
		}
		return filepath.Join(directory, path)
	}
	if call.Function.Name != "bash" && args.Path == "" {
		return "", errors.New("path must not be empty")
	}
	switch call.Function.Name {
	case "read":
		if args.Offset < 0 || (fields["limit"] != nil && args.Limit < 1) || args.Limit > math.MaxInt64-4 {
			return "", errors.New("offset must be nonnegative and limit a positive representable read size")
		}
		switch args.View {
		case "":
			args.View = "auto"
		case "auto", "text", "hex":
		default:
			return "", errors.New(`view must be "auto", "text" or "hex"`)
		}
		return readFile(resolve(args.Path), args.Offset, args.Limit, fields["limit"] != nil, args.View)
	case "write":
		err := os.WriteFile(resolve(args.Path), []byte(args.Content), 0o644)
		return "File written.", err
	case "edit":
		if args.Old == "" {
			return "", errors.New("old must not be empty")
		}
		path := resolve(args.Path)
		if err := editGuard(path, args.Binary); err != nil {
			return "", err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if strings.Count(string(b), args.Old) != 1 {
			return "", errors.New("old must match exactly once; file unchanged")
		}
		err = os.WriteFile(path, []byte(strings.Replace(string(b), args.Old, args.New, 1)), 0o644)
		return "Applied exact replacement.\n- " + args.Old + "\n+ " + args.New, err
	case "bash":
		if args.Command == "" {
			return "", errors.New("command must not be empty")
		}
		interpreter, err := bashProgram()
		if err != nil {
			return "", err
		}
		dir := directory
		if args.Cwd != "" {
			dir = resolve(args.Cwd)
		}
		if err := checkBashWalk(args.Command, directory, dir); err != nil {
			return "", err
		}
		cmd := exec.CommandContext(ctx, interpreter, "-c", args.Command)
		cmd.Dir = dir
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = 2 * time.Second
		capture := &toolOutput{progress: output}
		cmd.Stdout, cmd.Stderr = capture, capture
		err = cmd.Run()
		return capture.String(), err
	}
	return "", errors.New("unsupported tool")
}

// The capture bound limits diagnostic storage, never tool execution.
type toolOutput struct {
	mu       sync.Mutex
	text     strings.Builder
	dropped  bool
	progress func(string)
}

func (o *toolOutput) Write(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(b)
	remaining := 128*1024 - o.text.Len()
	if len(b) > remaining {
		b = b[:remaining]
		o.dropped = true
	}
	o.text.Write(b)
	if len(b) > 0 && o.progress != nil {
		o.progress(string(b))
	}
	return n, nil
}

func (o *toolOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	s := o.text.String()
	if o.dropped {
		s += "\n[output capture truncated; execution was not stopped]"
	}
	return s
}
