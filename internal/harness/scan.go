package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// search and grep share this core: one walk, one set of breadth rules, one
// authority header. The engine is Go (os.ReadDir in lexical order) with RE2;
// no external binary and no ignore files, so the same call means the same
// operation on every host.

const (
	scanEngine       = "Go directory walk (no ignore files; symlinks listed, never followed)"
	defaultMaxDepth  = 12
	maxMaxDepth      = 64
	defaultScanLimit = 200
	maxScanLimit     = 2000
	scanBudget       = 100000    // entries visited per call before stopping with a cursor
	scanByteCap      = 64 * 1024 // result bytes per call before stopping with a cursor
	grepLineCap      = 2048      // bytes of one matched line shown
	mtimeCandidates  = 10000
)

var defaultExcludes = []string{".git", "node_modules", "vendor", "result", ".direnv", "target", "dist", "__pycache__", "/nix/store"}

// scanArgs are the arguments both tools accept.
type scanArgs struct {
	Path     string    `json:"path"`
	Glob     string    `json:"glob"`
	MaxDepth *int      `json:"maxdepth"`
	Hidden   bool      `json:"hidden"`
	Exclude  *[]string `json:"exclude"`
	Limit    *int      `json:"limit"`
	Cursor   string    `json:"cursor"`
}

// scanner walks one root and keeps the account of what it did not look at.
type scanner struct {
	ctx      context.Context
	root     string
	rootDev  uint64
	maxDepth int
	hidden   bool
	excludes []string
	glob     string
	mounts   map[string]string
	// rootIsFile marks a root that is one named regular file rather than a
	// directory; rootInfo is its stat, needed because no ReadDir yields it.
	rootIsFile bool
	rootInfo   fs.FileInfo
	// after is the continuation cursor: entries at or before it in walk order
	// were covered by an earlier page.
	after []string
	// reenter visits the cursor entry itself again (grep resumes inside the
	// file it stopped in).
	reenter bool

	visited       int
	excluded      map[string]int
	hiddenSkipped int
	unreadable    int
	depthCut      int
	otherFS       []string
	budgetHit     bool
	last          string // last visited relative path, for a budget cursor
}

// newScanner validates the common arguments and classifies the root. A root
// on a stall-prone mount is refused; other wide roots are allowed, bounded
// and labeled. allowFile admits a root that is one regular file instead of a
// directory, which grep does and search does not.
func newScanner(ctx context.Context, anchor string, a scanArgs, allowFile bool) (*scanner, string, error) {
	root := anchor
	if a.Path != "" {
		root = a.Path
		if !filepath.IsAbs(root) {
			root = filepath.Join(anchor, root)
		}
	}
	root = filepath.Clean(root)
	mounts := mountTable()
	if reason := heldByStall(root, mounts); reason != "" {
		return nil, "", fmt.Errorf("refusing to walk %s (%s): name a path on a local filesystem", root, reason)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, "", err
	}
	rootIsFile := !info.IsDir()
	if rootIsFile {
		if !allowFile {
			return nil, "", fmt.Errorf("%s is not a directory; use read for one file", root)
		}
		// os.Stat has resolved any symlink, so a named link to a regular file
		// reads the way read reads it. Anything else is refused for the reason
		// irregular gives: reading one can block or never end.
		if !info.Mode().IsRegular() {
			return nil, "", fmt.Errorf("%s is neither a directory nor a regular file; not searched", root)
		}
	}
	s := &scanner{ctx: ctx, root: root, maxDepth: defaultMaxDepth, hidden: a.Hidden, excludes: defaultExcludes, glob: a.Glob, mounts: map[string]string{}, excluded: map[string]int{}}
	if rootIsFile {
		s.rootIsFile, s.rootInfo = true, info
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		s.rootDev = uint64(st.Dev)
	}
	for _, m := range mounts {
		s.mounts[m.point] = m.fstype
	}
	if a.MaxDepth != nil {
		if *a.MaxDepth < 1 || *a.MaxDepth > maxMaxDepth {
			return nil, "", fmt.Errorf("maxdepth must be 1..%d", maxMaxDepth)
		}
		s.maxDepth = *a.MaxDepth
	}
	if a.Exclude != nil {
		s.excludes = *a.Exclude
	}
	if a.Glob != "" {
		if _, err := path.Match(strings.ReplaceAll(a.Glob, "**", "*"), ""); err != nil {
			return nil, "", fmt.Errorf("glob %q is malformed: %v", a.Glob, err)
		}
	}
	if a.Cursor != "" {
		s.after = strings.Split(a.Cursor, "/")
	}
	return s, classifyScanRoot(root, anchor), nil
}

// classifyScanRoot labels the root relative to the conversation directory.
func classifyScanRoot(root, anchor string) string {
	anchor = filepath.Clean(anchor)
	resolved, anchorReal := realPath(root), realPath(anchor)
	switch {
	case resolved == anchorReal:
		return "the conversation directory"
	case within(resolved, anchorReal):
		return "inside the conversation directory"
	case resolved == "/":
		return "outside the conversation directory: the filesystem root"
	case within(anchorReal, resolved):
		return "outside the conversation directory: a parent of it"
	}
	for _, big := range enormousRoots {
		if resolved == big {
			return "outside the conversation directory: " + big + ", a very large tree"
		}
	}
	return "outside the conversation directory"
}

// compareWalk orders relative paths as the walk visits them: component by
// component, a directory before its contents.
func compareWalk(a, b []string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if c := strings.Compare(a[i], b[i]); c != 0 {
			return c
		}
	}
	return len(a) - len(b)
}

// isExcluded applies the exclude dialect: an entry without "/" matches a
// base name at any depth; an entry starting with "/" matches that path.
func (s *scanner) isExcluded(name, abs string) (string, bool) {
	for _, e := range s.excludes {
		if strings.HasPrefix(e, "/") {
			if abs == filepath.Clean(e) {
				return e, true
			}
		} else if name == e {
			return e, true
		}
	}
	return "", false
}

// matchGlob applies the glob dialect: path.Match per segment, "**" for any
// number of segments, and a glob without "/" matched against the base name.
func matchGlob(glob string, rel []string) bool {
	if glob == "" {
		return true
	}
	if !strings.Contains(glob, "/") {
		ok, _ := path.Match(glob, rel[len(rel)-1])
		return ok
	}
	return matchSegments(strings.Split(strings.Trim(glob, "/"), "/"), rel)
}

func matchSegments(pattern, rel []string) bool {
	if len(pattern) == 0 {
		return len(rel) == 0
	}
	if pattern[0] == "**" {
		for i := 0; i <= len(rel); i++ {
			if matchSegments(pattern[1:], rel[i:]) {
				return true
			}
		}
		return false
	}
	if len(rel) == 0 {
		return false
	}
	ok, _ := path.Match(pattern[0], rel[0])
	return ok && matchSegments(pattern[1:], rel[1:])
}

// walk visits entries below the root in walk order and calls visit for each
// one after the cursor. visit returns false to stop the walk. A root that is
// one named file visits that file alone, before any descend.
func (s *scanner) walk(visit func(rel []string, abs string, entry fs.DirEntry) bool) error {
	if s.rootIsFile {
		// One named file, visited under its base name — the same shape a
		// directory root gives, so every caller's callback works untouched.
		// Hidden and exclude rules are deliberately bypassed: they bound what
		// a walk turns up, not what the caller spelled out, so a named .env or
		// a named file under vendor is searched because it was asked for.
		name := filepath.Base(s.root)
		rel := []string{name}
		if s.after != nil && s.covered(rel) {
			return nil
		}
		s.visited, s.last = 1, name
		visit(rel, s.root, fs.FileInfoToDirEntry(s.rootInfo))
		return nil
	}
	var descend func(dir string, rel []string) (bool, error)
	descend = func(dir string, rel []string) (bool, error) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if len(rel) == 0 {
				return false, err
			}
			s.unreadable++
		}
		for _, entry := range entries {
			if err := s.ctx.Err(); err != nil {
				return false, err
			}
			name := entry.Name()
			childRel := append(append([]string(nil), rel...), name)
			abs := filepath.Join(dir, name)
			// An entry an earlier page covered is skipped, except a directory
			// on the way to the cursor, which is entered without being visited.
			onCursorPath := entry.IsDir() && s.after != nil && isPrefix(childRel, s.after)
			if s.after != nil && s.covered(childRel) && !onCursorPath {
				continue
			}
			if s.visited >= scanBudget {
				s.budgetHit = true
				return false, nil
			}
			s.visited++
			s.last = strings.Join(childRel, "/")
			if rule, ok := s.isExcluded(name, abs); ok {
				s.excluded[rule]++
				continue
			}
			if !s.hidden && strings.HasPrefix(name, ".") {
				s.hiddenSkipped++
				continue
			}
			if (s.after == nil || !s.covered(childRel)) && !visit(childRel, abs, entry) {
				return false, nil
			}
			if !entry.IsDir() {
				continue
			}
			if len(childRel) >= s.maxDepth {
				s.depthCut++
				continue
			}
			// A mount point is recognized from the table before it is
			// touched; a different device is the backstop for bind mounts.
			if fstype, ok := s.mounts[abs]; ok {
				s.otherFS = append(s.otherFS, abs+" ("+fstype+")")
				continue
			}
			if info, err := entry.Info(); err == nil {
				if st, ok := info.Sys().(*syscall.Stat_t); ok && s.rootDev != 0 && uint64(st.Dev) != s.rootDev {
					s.otherFS = append(s.otherFS, abs)
					continue
				}
			}
			if more, err := descend(abs, childRel); err != nil || !more {
				return more, err
			}
		}
		return true, nil
	}
	_, err := descend(s.root, nil)
	return err
}

// covered reports whether an earlier page already handled rel.
func (s *scanner) covered(rel []string) bool {
	c := compareWalk(rel, s.after)
	return c < 0 || c == 0 && !s.reenter
}

func isPrefix(prefix, full []string) bool {
	if len(prefix) > len(full) {
		return false
	}
	for i := range prefix {
		if prefix[i] != full[i] {
			return false
		}
	}
	return true
}

// header states the result's authority: root, classification, engine and
// every reason something was not looked at.
func (s *scanner) header(tool, class, extra string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%s root: %s (%s)]\n", tool, s.root, class)
	fmt.Fprintf(&b, "[engine: %s%s; maxdepth %d]\n", scanEngine, extra, s.maxDepth)
	var gaps []string
	if len(s.excluded) > 0 {
		var parts []string
		for _, rule := range sortedKeys(s.excluded) {
			parts = append(parts, fmt.Sprintf("%s ×%d", rule, s.excluded[rule]))
		}
		gaps = append(gaps, "excluded: "+strings.Join(parts, ", "))
	}
	if s.hiddenSkipped > 0 {
		gaps = append(gaps, fmt.Sprintf("hidden entries skipped: %d (pass hidden:true)", s.hiddenSkipped))
	}
	if s.depthCut > 0 {
		gaps = append(gaps, fmt.Sprintf("directories at maxdepth not entered: %d", s.depthCut))
	}
	if s.unreadable > 0 {
		gaps = append(gaps, fmt.Sprintf("unreadable directories: %d", s.unreadable))
	}
	if len(s.otherFS) > 0 {
		shown := s.otherFS[:min(len(s.otherFS), 5)]
		more := ""
		if len(s.otherFS) > len(shown) {
			more = fmt.Sprintf(" and %d more", len(s.otherFS)-len(shown))
		}
		gaps = append(gaps, "other filesystems not entered: "+strings.Join(shown, ", ")+more)
	}
	if len(gaps) == 0 {
		gaps = append(gaps, "nothing skipped")
	}
	fmt.Fprintf(&b, "[visited %d entries; %s]\n", s.visited, strings.Join(gaps, "; "))
	return b.String()
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// framePath renders a result path so it cannot forge framing: control
// characters, invalid UTF-8 and a leading '[' or '"' force a quoted form, and
// a leading '-' gains "./" so it is not read as an option.
func framePath(rel string) string {
	needsQuote := !utf8.ValidString(rel) || strings.HasPrefix(rel, "[") || strings.HasPrefix(rel, `"`) || strings.ContainsFunc(rel, func(r rune) bool { return r < 0x20 || r == 0x7f || r == utf8.RuneError })
	if needsQuote {
		return strconv.Quote(rel)
	}
	if strings.HasPrefix(rel, "-") {
		return "./" + rel
	}
	return rel
}

// frameText escapes control bytes other than tab, and invalid UTF-8, as
// \xNN, so a matched line is one output line and survives JSON unchanged.
func frameText(b []byte) string {
	var out strings.Builder
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		switch {
		case r == utf8.RuneError && size <= 1:
			fmt.Fprintf(&out, `\x%02x`, b[0])
		case r < 0x20 && r != '\t' || r == 0x7f:
			fmt.Fprintf(&out, `\x%02x`, r)
		default:
			out.Write(b[:size])
		}
		b = b[size:]
	}
	return out.String()
}

// footer says whether the result is complete, and where to continue if not.
func footer(capped bool, cursor, what string) string {
	if strings.HasPrefix(what, "partial:") {
		return "[" + what + "]"
	}
	if !capped {
		return "[complete: " + what + "]"
	}
	return fmt.Sprintf("[capped: %s; continue with cursor %s]", what, strconv.Quote(cursor))
}

func scanLimit(limit *int) (int, error) {
	if limit == nil {
		return defaultScanLimit, nil
	}
	if *limit < 1 || *limit > maxScanLimit {
		return 0, fmt.Errorf("limit must be 1..%d", maxScanLimit)
	}
	return *limit, nil
}

// runSearch implements the search tool: entries by name and attribute.
func runSearch(ctx context.Context, anchor string, raw string) (string, error) {
	var a struct {
		scanArgs
		Type           string `json:"type"`
		MtimeAfterDays *int   `json:"mtime_after_days"`
		SizeGT         *int64 `json:"size_gt"`
		SizeLT         *int64 `json:"size_lt"`
		Executable     bool   `json:"executable"`
		Sort           string `json:"sort"`
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return "", err
	}
	switch a.Type {
	case "", "any", "file", "dir", "symlink":
	default:
		return "", errors.New(`type must be "any", "file", "dir" or "symlink"`)
	}
	switch a.Sort {
	case "", "path", "mtime":
	default:
		return "", errors.New(`sort must be "path" or "mtime"`)
	}
	if a.Sort == "mtime" && a.Cursor != "" {
		return "", errors.New(`cursor applies to sort "path" only; sort "mtime" ranks one bounded candidate set`)
	}
	if a.MtimeAfterDays != nil && *a.MtimeAfterDays < 0 || a.SizeGT != nil && *a.SizeGT < 0 || a.SizeLT != nil && *a.SizeLT < 0 {
		return "", errors.New("mtime_after_days, size_gt and size_lt must be nonnegative")
	}
	limit, err := scanLimit(a.Limit)
	if err != nil {
		return "", err
	}
	s, class, err := newScanner(ctx, anchor, a.scanArgs, false)
	if err != nil {
		return "", err
	}
	var since time.Time
	if a.MtimeAfterDays != nil && *a.MtimeAfterDays > 0 {
		since = time.Now().AddDate(0, 0, -*a.MtimeAfterDays)
	}
	needInfo := !since.IsZero() || a.SizeGT != nil || a.SizeLT != nil || a.Executable || a.Sort == "mtime"
	type hit struct {
		line  string
		rel   string
		mtime time.Time
	}
	var hits []hit
	bytesOut, capped, cursor := 0, false, ""
	ceiling := false
	err = s.walk(func(rel []string, _ string, entry fs.DirEntry) bool {
		kind := "f"
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			kind = "l"
		case entry.IsDir():
			kind = "d"
		case !entry.Type().IsRegular():
			kind = "o"
		}
		if a.Type == "file" && kind != "f" || a.Type == "dir" && kind != "d" || a.Type == "symlink" && kind != "l" {
			return true
		}
		if !matchGlob(a.Glob, rel) {
			return true
		}
		var mtime time.Time
		if needInfo {
			info, err := entry.Info()
			if err != nil {
				return true
			}
			mtime = info.ModTime()
			if !since.IsZero() && mtime.Before(since) || a.SizeGT != nil && info.Size() <= *a.SizeGT || a.SizeLT != nil && info.Size() >= *a.SizeLT || a.Executable && (kind != "f" || info.Mode()&0o111 == 0) {
				return true
			}
		}
		relPath := strings.Join(rel, "/")
		line := kind + " " + framePath(relPath)
		if a.Sort == "mtime" {
			if len(hits) >= mtimeCandidates {
				ceiling = true
				return false
			}
			hits = append(hits, hit{line, relPath, mtime})
			return true
		}
		if len(hits) >= limit || bytesOut+len(line)+1 > scanByteCap {
			capped = true
			if len(hits) > 0 {
				cursor = hits[len(hits)-1].rel
			}
			return false
		}
		hits = append(hits, hit{line, relPath, mtime})
		bytesOut += len(line) + 1
		return true
	})
	if err != nil {
		return "", err
	}
	if s.budgetHit && !capped {
		capped, cursor = true, s.last
	}
	extra := ""
	what := fmt.Sprintf("%d entries listed", len(hits))
	if a.Sort == "mtime" {
		sort.SliceStable(hits, func(i, j int) bool { return hits[i].mtime.After(hits[j].mtime) })
		extra = fmt.Sprintf("; sorted newest first over %d candidates", len(hits))
		if ceiling || s.budgetHit {
			extra += " (candidate ceiling reached: older or later entries may rank higher)"
		}
		candidates := len(hits)
		if len(hits) > limit {
			hits = hits[:limit]
		}
		what = fmt.Sprintf("newest %d of %d candidates listed", len(hits), candidates)
		if ceiling || s.budgetHit {
			what = fmt.Sprintf("partial: newest %d of a bounded candidate set; narrow path, glob or maxdepth", len(hits))
		}
		capped = false
	}
	var out strings.Builder
	out.WriteString(s.header("search", class, extra+"; glob "+describeGlob(a.Glob)))
	for _, h := range hits {
		out.WriteString(h.line)
		out.WriteByte('\n')
	}
	out.WriteString(footer(capped, cursor, what))
	return out.String(), nil
}

func describeGlob(glob string) string {
	if glob == "" {
		return "none"
	}
	return strconv.Quote(glob)
}

// runGrep implements the grep tool: file contents by RE2 pattern.
func runGrep(ctx context.Context, anchor string, raw string) (string, error) {
	var a struct {
		scanArgs
		Pattern          string `json:"pattern"`
		FixedStrings     bool   `json:"fixed_strings"`
		IgnoreCase       bool   `json:"ignore_case"`
		SmartCase        bool   `json:"smart_case"`
		ContextBefore    int    `json:"context_before"`
		ContextAfter     int    `json:"context_after"`
		Count            bool   `json:"count"`
		FilesWithMatches bool   `json:"files_with_matches"`
		Text             bool   `json:"text"`
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return "", err
	}
	if a.Pattern == "" {
		return "", errors.New("pattern must not be empty")
	}
	if a.ContextBefore < 0 || a.ContextAfter < 0 || a.ContextBefore > 20 || a.ContextAfter > 20 {
		return "", errors.New("context_before and context_after must be 0..20")
	}
	if a.Count && a.FilesWithMatches {
		return "", errors.New("count and files_with_matches are exclusive")
	}
	expr := a.Pattern
	if a.FixedStrings {
		expr = regexp.QuoteMeta(expr)
	}
	fold := a.IgnoreCase || a.SmartCase && !hasUpper(a.Pattern)
	if fold {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return "", fmt.Errorf("pattern is not valid RE2 (Go regexp): %v; RE2 has no lookaround and no backreferences", err)
	}
	limit, err := scanLimit(a.Limit)
	if err != nil {
		return "", err
	}
	// A grep cursor is "<line>:<path>", resuming inside that file after that
	// line, or "end:<path>", resuming after that path.
	resumeLine := -1
	if a.Cursor != "" {
		n, rest, ok := strings.Cut(a.Cursor, ":")
		line, convErr := strconv.Atoi(n)
		if !ok || rest == "" || n != "end" && (convErr != nil || line < 0) {
			return "", errors.New(`cursor must be one grep returned ("<line>:<path>" or "end:<path>")`)
		}
		if n != "end" {
			resumeLine = line
		}
		a.Cursor = rest
	}
	s, class, err := newScanner(ctx, anchor, a.scanArgs, true)
	if err != nil {
		return "", err
	}
	s.reenter = resumeLine >= 0
	lineMode := !a.Count && !a.FilesWithMatches
	var out strings.Builder
	results, files, matchedFiles, binarySkipped, nonRegular, unreadableFiles := 0, 0, 0, 0, 0, 0
	capped, cursor := false, ""
	err = s.walk(func(rel []string, abs string, entry fs.DirEntry) bool {
		if entry.IsDir() {
			return true
		}
		if !entry.Type().IsRegular() {
			nonRegular++
			return true
		}
		if !matchGlob(a.Glob, rel) {
			return true
		}
		relPath := strings.Join(rel, "/")
		start := 0
		if s.reenter && compareWalk(rel, s.after) == 0 {
			start = resumeLine
		}
		if results >= limit {
			capped, cursor = true, strconv.Itoa(start)+":"+relPath
			return false
		}
		f, err := os.Open(abs)
		if err != nil {
			unreadableFiles++
			return true
		}
		defer func() { _ = f.Close() }()
		if !a.Text {
			class, err := classifyHead(f)
			if err != nil {
				unreadableFiles++
				return true
			}
			if class.binary {
				binarySkipped++
				return true
			}
		}
		files++
		budget := limit - results
		r := grepFile(f, framePath(relPath), re, grepMode{a.ContextBefore, a.ContextAfter, a.Count, a.FilesWithMatches}, start, budget, scanByteCap-out.Len(), &out)
		if r.err != nil {
			unreadableFiles++
			return true
		}
		if r.matched > 0 {
			matchedFiles++
			if lineMode {
				results += r.matched
			} else {
				results++
			}
		}
		if r.stop {
			capped, cursor = true, strconv.Itoa(r.lastLine)+":"+relPath
			return false
		}
		return true
	})
	if err != nil {
		return "", err
	}
	if s.budgetHit && !capped {
		capped, cursor = true, "end:"+s.last
	}
	mode := "matching lines"
	switch {
	case a.Count:
		mode = "match counts per file"
	case a.FilesWithMatches:
		mode = "files with matches"
	}
	caseRule := "case-sensitive"
	if fold {
		caseRule = "case-insensitive"
	}
	extra := fmt.Sprintf("; regex RE2 (Go regexp, no lookaround or backreferences), %s, per line; glob %s", caseRule, describeGlob(a.Glob))
	header := s.header("grep", class, extra)
	var fileGaps []string
	if binarySkipped > 0 {
		fileGaps = append(fileGaps, fmt.Sprintf("binary files skipped: %d (pass text:true)", binarySkipped))
	}
	if nonRegular > 0 {
		fileGaps = append(fileGaps, fmt.Sprintf("non-regular entries not opened (symlinks, pipes, devices): %d", nonRegular))
	}
	if unreadableFiles > 0 {
		fileGaps = append(fileGaps, fmt.Sprintf("unreadable files: %d", unreadableFiles))
	}
	if len(fileGaps) > 0 {
		header += "[" + strings.Join(fileGaps, "; ") + "]\n"
	}
	what := fmt.Sprintf("%d files searched, %d with matches; output is %s", files, matchedFiles, mode)
	return header + out.String() + footer(capped, cursor, what), nil
}

// hasUpper reports an uppercase literal in a pattern, skipping the character
// after a backslash so classes like \S and \W do not count.
func hasUpper(pattern string) bool {
	escaped := false
	for _, r := range pattern {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		if unicode.IsUpper(r) {
			return true
		}
	}
	return false
}

type grepMode struct {
	before, after           int
	count, filesWithMatches bool
}

type grepResult struct {
	stop     bool
	matched  int
	lastLine int
	err      error
}

// grepFile searches one file after line start and writes results to out. It
// stops when the match budget or the byte budget is spent; lastLine is then
// the last line fully covered, so a cursor resumes after it.
func grepFile(f io.Reader, name string, re *regexp.Regexp, mode grepMode, start, budget, bytesLeft int, out *strings.Builder) grepResult {
	reader := bufio.NewReaderSize(f, 64*1024)
	type held struct {
		n    int
		text []byte
	}
	var ring []held
	lineNo, afterLeft, lastPrinted, matched := 0, 0, 0, 0
	emit := func(s string) bool {
		if len(s) > bytesLeft {
			return false
		}
		bytesLeft -= len(s)
		out.WriteString(s)
		return true
	}
	show := func(n int, text []byte, sep string) bool {
		if lastPrinted > 0 && n > lastPrinted+1 && (mode.before > 0 || mode.after > 0) && !emit("--\n") {
			return false
		}
		lastPrinted = n
		suffix := ""
		if len(text) > grepLineCap {
			text, suffix = text[:grepLineCap], fmt.Sprintf(" [line truncated at %d bytes]", grepLineCap)
		}
		return emit(name + sep + strconv.Itoa(n) + sep + frameText(text) + suffix + "\n")
	}
	lineMode := !mode.count && !mode.filesWithMatches
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) == 0 && readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return grepResult{matched: matched, lastLine: lineNo, err: readErr}
		}
		lineNo++
		text := bytes.TrimSuffix(line, []byte("\n"))
		if lineNo > start {
			switch {
			case re.Match(text):
				if lineMode && matched >= budget {
					return grepResult{stop: true, matched: matched, lastLine: lineNo - 1}
				}
				if lineMode {
					for _, h := range ring {
						if h.n > lastPrinted && !show(h.n, h.text, "-") {
							return grepResult{stop: true, matched: matched, lastLine: lineNo - 1}
						}
					}
					ring = ring[:0]
					if !show(lineNo, text, ":") {
						return grepResult{stop: true, matched: matched, lastLine: lineNo - 1}
					}
					afterLeft = mode.after
				}
				matched++
			case lineMode && afterLeft > 0:
				afterLeft--
				if !show(lineNo, text, "-") {
					return grepResult{stop: true, matched: matched, lastLine: lineNo - 1}
				}
			case lineMode && mode.before > 0:
				ring = append(ring, held{lineNo, text})
				if len(ring) > mode.before {
					ring = ring[1:]
				}
			}
		}
		if readErr != nil || mode.filesWithMatches && matched > 0 {
			break
		}
	}
	if matched > 0 && !lineMode {
		line := name
		if mode.count {
			line += ":" + strconv.Itoa(matched)
		}
		if !emit(line + "\n") {
			return grepResult{stop: true, lastLine: start}
		}
	}
	return grepResult{matched: matched, lastLine: lineNo}
}
