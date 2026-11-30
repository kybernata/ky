package harness

import (
	"fmt"
	"path/filepath"
	"strings"
)

// The bash walk check is a tripwire, not a boundary. It reads the command
// text literally, acts only on what it can prove (a known recursive-walk verb
// whose root is a literal path or the typed cwd), and lets everything else
// run untouched: expansions, substitutions, subshells, globs, xargs, heredocs
// and wrappers it does not know. A wrong refusal teaches the model to route
// around the check, so unprovable means silent.

// walkVerb describes how one recursive-walk command names its roots.
type walkVerb struct {
	// recursive lists flags that make the verb walk; empty means it always
	// walks. A short entry ("r") also matches inside a cluster ("-rn").
	recursive []string
	// shortValue lists short options that consume a value; longValue lists
	// long options that take the next word when written without "=".
	shortValue string
	longValue  []string
	// leading counts operands before the paths (a pattern, a mode, an owner).
	// patternFlags remove that leading operand when present.
	leading      int
	patternFlags []string
	// defaultDot walks the working directory when no path operand is given.
	defaultDot bool
	// xdev lists flags that keep the walk on the root's filesystem.
	xdev []string
	// absoluteOnly considers only absolute path operands (tar members are
	// relative to -C, which the check does not model).
	absoluteOnly bool
}

// walkVerbs is the reviewable table of verbs the check recognizes.
var walkVerbs = map[string]walkVerb{
	"find":  {}, // parsed separately: its paths precede the expression.
	"grep":  {recursive: []string{"r", "R", "--recursive", "--dereference-recursive"}, shortValue: "efmABCdD", longValue: []string{"--regexp", "--file", "--max-count", "--after-context", "--before-context", "--context", "--directories", "--devices", "--exclude-from", "--label", "--color", "--colour", "--binary-files"}, leading: 1, patternFlags: []string{"e", "f", "--regexp", "--file"}, defaultDot: true},
	"egrep": {recursive: []string{"r", "R", "--recursive", "--dereference-recursive"}, shortValue: "efmABCdD", leading: 1, patternFlags: []string{"e", "f", "--regexp", "--file"}, defaultDot: true},
	"rg":    {shortValue: "eftTgmABCjMEr", longValue: []string{"--regexp", "--file", "--type", "--type-not", "--glob", "--iglob", "--max-count", "--after-context", "--before-context", "--context", "--threads", "--max-columns", "--encoding", "--replace", "--max-depth", "--max-filesize", "--type-add", "--sort", "--sortr", "--color", "--colors", "--engine", "--pre", "--pre-glob", "--ignore-file", "--path-separator", "--context-separator", "--field-match-separator", "--field-context-separator", "--dfa-size-limit", "--regex-size-limit"}, leading: 1, patternFlags: []string{"e", "f", "--regexp", "--file", "--files", "--type-list"}, defaultDot: true, xdev: []string{"--one-file-system"}},
	"ag":    {shortValue: "ABCGgm", longValue: []string{"--after", "--before", "--context", "--file-search-regex", "--max-count", "--depth", "--ignore", "--pager", "--workers"}, leading: 1, patternFlags: []string{"g"}, defaultDot: true, xdev: []string{"--one-device"}},
	"du":    {shortValue: "dBtX", longValue: []string{"--max-depth", "--block-size", "--threshold", "--exclude-from", "--files0-from", "--time-style"}, defaultDot: true, xdev: []string{"x", "--one-file-system"}},
	"tree":  {shortValue: "LPIo", longValue: []string{"--filelimit", "--timefmt", "--charset", "--sort"}, defaultDot: true, xdev: []string{"x"}},
	"cloc":  {},
	"chmod": {recursive: []string{"R", "--recursive"}, leading: 1, patternFlags: []string{"--reference"}},
	"chown": {recursive: []string{"R", "--recursive"}, leading: 1, patternFlags: []string{"--reference"}},
	"rsync": {shortValue: "eBfT", longValue: []string{"--rsh", "--filter", "--exclude", "--include", "--exclude-from", "--include-from", "--files-from", "--temp-dir", "--compare-dest", "--copy-dest", "--link-dest", "--backup-dir", "--suffix", "--chmod", "--rsync-path", "--log-file", "--partial-dir", "--timeout", "--bwlimit", "--max-size", "--min-size"}, xdev: []string{"x", "--one-file-system"}},
	"tar":   {absoluteOnly: true, xdev: []string{"--one-file-system"}},
}

// walkWrappers run the next word as a command; the check looks through them.
var walkWrappers = map[string]bool{"time": true, "command": true, "exec": true, "nohup": true}

// enormousRoots are refused only when a walk's root is exactly one of them; a
// path below an entry is an ordinary named target.
var enormousRoots = []string{"/nix/store", "/proc", "/sys", "/dev", "/run", "/home", "/Users", "/var", "/usr"}

// shellWord is one lexed word. literal is false when the word's meaning
// depends on the shell: expansions, substitutions, globs, tilde or braces.
type shellWord struct {
	text    string
	literal bool
}

// lexSegments splits a command into simple commands of words. Segments that
// open a subshell or group are dropped, and lexing stops at a heredoc, whose
// body is data rather than commands.
func lexSegments(command string) [][]shellWord {
	var segments [][]shellWord
	var words []shellWord
	var word strings.Builder
	inWord, literal, skipSegment, redirectTarget := false, true, false, false
	endWord := func() {
		if inWord {
			if redirectTarget {
				redirectTarget = false
			} else {
				words = append(words, shellWord{word.String(), literal})
			}
		}
		word.Reset()
		inWord, literal = false, true
	}
	endSegment := func() {
		endWord()
		redirectTarget = false
		if len(words) > 0 && !skipSegment {
			segments = append(segments, words)
		}
		words, skipSegment = nil, false
	}
	r := []rune(command)
	for i := 0; i < len(r); i++ {
		c := r[i]
		switch {
		case c == '\\':
			inWord = true
			if i+1 < len(r) {
				i++
				if r[i] != '\n' {
					word.WriteRune(r[i])
				}
			}
		case c == '\'':
			inWord = true
			j := i + 1
			for j < len(r) && r[j] != '\'' {
				word.WriteRune(r[j])
				j++
			}
			i = j
		case c == '"':
			inWord = true
			j := i + 1
			for j < len(r) && r[j] != '"' {
				if r[j] == '\\' && j+1 < len(r) && strings.ContainsRune("$`\"\\\n", r[j+1]) {
					j++
				} else if r[j] == '$' || r[j] == '`' {
					literal = false
				}
				word.WriteRune(r[j])
				j++
			}
			i = j
		case c == ' ' || c == '\t':
			endWord()
		case c == '\n' || c == ';':
			endSegment()
		case c == '|' || (c == '&' && (i+1 >= len(r) || r[i+1] != '>')):
			if i+1 < len(r) && r[i+1] == c {
				i++
			}
			endSegment()
		case c == '#' && !inWord:
			for i < len(r) && r[i] != '\n' {
				i++
			}
			endSegment()
		case c == '(' || c == ')' || ((c == '{' || c == '}') && !inWord && (i+1 >= len(r) || r[i+1] == ' ' || r[i+1] == '\t' || r[i+1] == '\n')):
			// A subshell, group or process substitution: its contents are
			// not modeled, so the segment runs untouched.
			if c == '(' && inWord && strings.HasSuffix(word.String(), "$") {
				literal = false
			}
			skipSegment = true
			inWord = true
		case c == '<' || c == '>' || c == '&':
			// Redirection: a pure-digit word before it is a descriptor, and
			// the following word is a target, not an operand.
			if inWord && strings.Trim(word.String(), "0123456789") == "" {
				word.Reset()
				inWord = false
			}
			endWord()
			if c == '<' && i+1 < len(r) && r[i+1] == '<' && (i+2 >= len(r) || r[i+2] != '<') {
				endSegment()
				return segments // heredoc: the rest is data.
			}
			if c == '<' && i+1 < len(r) && r[i+1] == '(' || c == '>' && i+1 < len(r) && r[i+1] == '(' {
				skipSegment = true
			}
			for i+1 < len(r) && strings.ContainsRune("<>&|", r[i+1]) {
				i++
			}
			redirectTarget = true
		default:
			inWord = true
			switch {
			case c == '$' || c == '`':
				literal = false
			case c == '*' || c == '?' || c == '[' || c == '{':
				literal = false
			case c == '~' && word.Len() == 0:
				literal = false
			}
			word.WriteRune(c)
		}
	}
	endSegment()
	return segments
}

// walkRoot is one root a walk command names, and whether the command stays on
// that root's filesystem.
type walkRoot struct {
	path string
	xdev bool
	// stayFlag is the verb's own option for staying on one filesystem, or
	// empty when it has none.
	stayFlag string
}

// walkRoots returns the provable roots of one simple command, relative paths
// joined onto dir. An unknown verb or an unprovable operand yields nothing.
func walkRoots(words []shellWord, dir string) []walkRoot {
	for len(words) > 0 && words[0].literal && isAssignment(words[0].text) {
		words = words[1:]
	}
	for len(words) > 0 && words[0].literal && walkWrappers[words[0].text] {
		words = words[1:]
	}
	if len(words) == 0 || !words[0].literal {
		return nil
	}
	name := filepath.Base(words[0].text)
	verb, ok := walkVerbs[name]
	if !ok {
		return nil
	}
	var operands []shellWord
	var xdev bool
	if name == "find" {
		operands, xdev = findOperands(words[1:])
	} else {
		var walks bool
		operands, walks, xdev = verbOperands(name, verb, words[1:])
		if !walks {
			return nil
		}
	}
	var roots []walkRoot
	for _, operand := range operands {
		if !operand.literal || operand.text == "" || strings.Contains(operand.text, ":") && name == "rsync" {
			continue
		}
		if verb.absoluteOnly && !filepath.IsAbs(operand.text) {
			continue
		}
		path := operand.text
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		roots = append(roots, walkRoot{filepath.Clean(path), xdev, stayFlag(name, verb)})
	}
	return roots
}

// stayFlag spells the verb's stay-on-one-filesystem option for a refusal hint.
func stayFlag(name string, verb walkVerb) string {
	if name == "find" {
		return "find -xdev"
	}
	if len(verb.xdev) == 0 {
		return ""
	}
	if flag := verb.xdev[0]; len(flag) == 1 {
		return name + " -" + flag
	}
	return name + " " + verb.xdev[0]
}

func isAssignment(word string) bool {
	name, _, ok := strings.Cut(word, "=")
	if !ok || name == "" {
		return false
	}
	for i, c := range name {
		letter := c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
		digit := i > 0 && c >= '0' && c <= '9'
		if !letter && !digit {
			return false
		}
	}
	return true
}

// findOperands returns find's starting points: the words after its global
// options and before the first expression token. None means ".".
func findOperands(args []shellWord) ([]shellWord, bool) {
	i := 0
options:
	for i < len(args) && args[i].literal {
		switch t := args[i].text; {
		case t == "-H" || t == "-L" || t == "-P" || strings.HasPrefix(t, "-O"):
			i++
		case t == "-D":
			i += 2
		default:
			break options
		}
	}
	var operands []shellWord
	for i < len(args) {
		t := args[i].text
		if args[i].literal && (strings.HasPrefix(t, "-") || t == "!" || t == "(") {
			break
		}
		operands = append(operands, args[i])
		i++
	}
	xdev := false
	for _, w := range args[min(i, len(args)):] {
		xdev = xdev || w.literal && (w.text == "-xdev" || w.text == "-mount")
	}
	if len(operands) == 0 {
		operands = []shellWord{{".", true}}
	}
	return operands, xdev
}

// verbOperands parses getopt-style arguments, with options allowed among
// operands as GNU tools permute them.
func verbOperands(name string, verb walkVerb, args []shellWord) (operands []shellWord, walks, xdev bool) {
	has := func(set []string, flag string) bool {
		for _, s := range set {
			if s == flag {
				return true
			}
		}
		return false
	}
	walks = len(verb.recursive) == 0
	leading := verb.leading
	tarCreate := false
	skipNext, endOfOptions := false, false
	for i, w := range args {
		if skipNext {
			skipNext = false
			continue
		}
		t := w.text
		switch {
		case endOfOptions || !w.literal || t == "-" || !strings.HasPrefix(t, "-"):
			if name == "tar" && i == 0 && w.literal && !strings.HasPrefix(t, "-") {
				// Old-style bundled tar flags: "czf out.tgz dir".
				tarCreate = strings.ContainsRune(t, 'c')
				skipNext = strings.ContainsRune(t, 'f')
				continue
			}
			operands = append(operands, w)
		case t == "--":
			endOfOptions = true
		case strings.HasPrefix(t, "--"):
			flag, _, inline := strings.Cut(t, "=")
			walks = walks || has(verb.recursive, flag)
			xdev = xdev || has(verb.xdev, flag)
			if has(verb.patternFlags, flag) {
				leading = 0
			}
			if name == "tar" && flag == "--create" {
				tarCreate = true
			}
			if name == "tar" && flag == "--file" && !inline {
				skipNext = true
			}
			if !inline && has(verb.longValue, flag) {
				skipNext = true
			}
		default:
			cluster := t[1:]
			for j, c := range cluster {
				flag := string(c)
				walks = walks || has(verb.recursive, flag)
				xdev = xdev || has(verb.xdev, flag)
				if has(verb.patternFlags, flag) {
					leading = 0
				}
				if name == "tar" && c == 'c' {
					tarCreate = true
				}
				if strings.ContainsRune(verb.shortValue, c) || name == "tar" && (c == 'f' || c == 'C') {
					skipNext = j == len(cluster)-1
					break
				}
			}
		}
	}
	if name == "tar" {
		walks = tarCreate
	}
	if leading > len(operands) {
		return nil, false, false
	}
	operands = operands[leading:]
	if len(operands) == 0 && verb.defaultDot {
		operands = []shellWord{{".", true}}
	}
	return operands, walks, xdev
}

// checkBashWalk returns a refusal when a provable walk root in command falls
// under the breadth policy, or nil. anchor is the conversation directory and
// dir is where the command runs (the anchor or the typed cwd).
func checkBashWalk(command, anchor, dir string) error {
	segments := lexSegments(command)
	var roots []walkRoot
	for _, segment := range segments {
		roots = append(roots, walkRoots(segment, dir)...)
	}
	if len(roots) == 0 {
		return nil
	}
	anchor = filepath.Clean(anchor)
	anchorReal := realPath(anchor)
	mounts := mountTable()
	for _, root := range roots {
		if reason := walkRefusal(root, anchor, anchorReal, mounts); reason != "" {
			hint := "pass cwd=<a narrower directory>, name a narrower path, or use search/grep with path=<root> (bounded, and they report what they skip)"
			if strings.HasPrefix(reason, "the walk reaches") && root.stayFlag != "" {
				hint += ", or keep the walk on one filesystem (" + root.stayFlag + ")"
			}
			return fmt.Errorf("refusing walk rooted at %s (%s): %s. This is a breadth tripwire, not a permission boundary", root.path, reason, hint)
		}
	}
	return nil
}

// walkRefusal applies the root policy in order: inside the conversation
// directory is always silent; then a root on a stall-prone mount, /, a parent
// of the conversation directory, an exact enormous root, and a stall-prone
// mount below the root are refused.
func walkRefusal(root walkRoot, anchor, anchorReal string, mounts []mount) string {
	if within(root.path, anchor) || within(root.path, anchorReal) {
		return ""
	}
	// The mount table is consulted on the literal path before anything
	// touches it, because stat on a dead network mount can block.
	if reason := heldByStall(root.path, mounts); reason != "" {
		return reason
	}
	resolved := realPath(root.path)
	if within(resolved, anchorReal) {
		return ""
	}
	if root.path == "/" || resolved == "/" {
		return "the filesystem root"
	}
	if within(anchor, root.path) || within(anchorReal, resolved) {
		return "a parent of the conversation directory " + anchor
	}
	for _, big := range enormousRoots {
		if root.path == big || resolved == big {
			return big + " is very large"
		}
	}
	if reason := heldByStall(resolved, mounts); reason != "" {
		return reason
	}
	if root.xdev {
		return ""
	}
	return reachesStall(resolved, mounts)
}

// within reports whether path is base or below it.
func within(path, base string) bool {
	return path == base || base == "/" || strings.HasPrefix(path, base+"/")
}

// realPath resolves symlinks where it can and otherwise keeps the cleaned
// path; a root that does not exist fails the command on its own.
func realPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// heldByStall names the stall-prone mount that holds root, if any.
func heldByStall(root string, mounts []mount) string {
	var holder mount
	for _, m := range mounts {
		if within(root, m.point) && len(m.point) >= len(holder.point) {
			holder = m
		}
	}
	if holder.point != "" && stallProne(holder.fstype) {
		return fmt.Sprintf("it is on a %s mount at %s, where a walk can hang with no timeout", holder.fstype, holder.point)
	}
	return ""
}

// reachesStall names a stall-prone mount below root, which a walk that does
// not stay on one filesystem descends into.
func reachesStall(root string, mounts []mount) string {
	for _, m := range mounts {
		if stallProne(m.fstype) && m.point != root && within(m.point, root) {
			return fmt.Sprintf("the walk reaches a %s mount at %s, where it can hang with no timeout", m.fstype, m.point)
		}
	}
	return ""
}

// stallProne lists network and FUSE filesystem types. fuseblk is a local
// block device through FUSE and is not included.
func stallProne(fstype string) bool {
	switch fstype {
	case "nfs", "nfs4", "cifs", "smb3", "smbfs", "9p", "fuse", "sshfs", "ceph", "glusterfs", "davfs", "afs", "afpfs", "webdav", "macfuse", "osxfuse":
		return true
	}
	return strings.HasPrefix(fstype, "fuse.")
}

type mount struct{ point, fstype string }

// mountTable is replaceable in tests; the platform implementation reads the
// table without touching the mounted filesystems.
var mountTable = platformMounts
