package harness

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"unicode/utf8"
)

// headSize is the fixed prefix every file is classified by, whatever offset
// a read asks for, so one file has one classification.
const headSize = 512

// fileClass is the head classification of one file.
type fileClass struct {
	binary bool
	// kind is the detected content type, for labels.
	kind string
}

// classifyHead reads the first headSize bytes of f. A NUL byte, or a content
// type outside text (and PostScript, which is text), classifies it binary.
func classifyHead(f io.ReaderAt) (fileClass, error) {
	head := make([]byte, headSize)
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return fileClass{}, err
	}
	head = head[:n]
	if n == 0 {
		return fileClass{kind: "empty"}, nil
	}
	kind := http.DetectContentType(head)
	textual := strings.HasPrefix(kind, "text/") || strings.HasPrefix(kind, "application/postscript")
	return fileClass{binary: bytes.IndexByte(head, 0) >= 0 || !textual, kind: kind}, nil
}

// irregular refuses files whose reads can block or never end. A regular file
// or a directory passes; the caller's open reports a directory itself.
func irregular(info fs.FileInfo) error {
	mode := info.Mode()
	if mode.IsRegular() || mode.IsDir() {
		return nil
	}
	kind := "special file"
	switch {
	case mode&fs.ModeNamedPipe != 0:
		kind = "named pipe"
	case mode&fs.ModeSocket != 0:
		kind = "socket"
	case mode&fs.ModeCharDevice != 0:
		kind = "character device"
	case mode&fs.ModeDevice != 0:
		kind = "block device"
	}
	return fmt.Errorf("%s is a %s; file tools refuse non-regular files because reading one can block or never end", info.Name(), kind)
}

// statRegular stats before anything opens the path: opening a named pipe
// for reading blocks until a writer appears, so the refusal must come first.
func statRegular(path string) (fs.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	return info, irregular(info)
}

// textWindow reports whether a window can travel as tool text unchanged:
// valid UTF-8 and no NUL. Invalid bytes would otherwise be replaced with
// U+FFFD on the way to the provider without notice.
func textWindow(b []byte) bool {
	return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
}

// finishRune extends a cut at limit by up to 3 bytes so it does not split a
// UTF-8 sequence, the same rule read_history uses.
func finishRune(b []byte, limit int) int {
	end := limit
	for end < len(b) && end < limit+3 && !utf8.RuneStart(b[end]) {
		end++
	}
	return end
}

// hexDump renders b as 16-byte lines: absolute offset, hex pairs, and an
// ASCII column where non-printing bytes are dots.
func hexDump(b []byte, offset int64) string {
	var out strings.Builder
	for i := 0; i < len(b); i += 16 {
		line := b[i:min(i+16, len(b))]
		fmt.Fprintf(&out, "%08x: ", offset+int64(i))
		for j := 0; j < 16; j++ {
			if j < len(line) {
				fmt.Fprintf(&out, "%02x", line[j])
			} else {
				out.WriteString("  ")
			}
			if j%2 == 1 {
				out.WriteByte(' ')
			}
		}
		out.WriteByte(' ')
		for _, c := range line {
			if c < 0x20 || c > 0x7e {
				c = '.'
			}
			out.WriteByte(c)
		}
		out.WriteByte('\n')
	}
	return out.String()
}

const (
	defaultTextLimit = 65536
	defaultHexLimit  = 4096
)

// readFile implements the read tool: classify by the fixed head, then return
// the requested window as text when it can travel unchanged, or as a labeled
// hexdump otherwise. It refuses only non-regular files.
func readFile(path string, offset, limit int64, limitSet bool, view string) (string, error) {
	info, err := statRegular(path)
	if err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	if info.IsDir() {
		return "", fmt.Errorf("%s is a directory; use search to list it", path)
	}
	class, err := classifyHead(f)
	if err != nil {
		return "", err
	}
	hex := view == "hex" || view == "auto" && class.binary
	if !limitSet {
		limit = defaultTextLimit
		if hex {
			limit = defaultHexLimit
		}
	}
	b, err := io.ReadAll(io.NewSectionReader(f, offset, limit+4))
	if err != nil {
		return "", err
	}
	if !hex {
		end := len(b)
		if int64(end) > limit {
			end = finishRune(b, int(limit))
		}
		window := b[:end]
		if textWindow(window) {
			out := string(window)
			if end < len(b) {
				out += fmt.Sprintf("\n[capture truncated; continue with offset %d]", offset+int64(end))
			}
			return out, nil
		}
		if view == "text" {
			return "", fmt.Errorf("bytes %d-%d are not valid UTF-8 text (NUL or invalid sequence); use read with view:\"hex\" to see them", offset, offset+int64(end))
		}
		// auto on a text-classified file whose window holds non-text bytes:
		// show this window as hex, and say why.
		hex = true
		if !limitSet {
			limit = min(limit, defaultHexLimit)
		}
	}
	window := b[:min(int64(len(b)), limit)]
	size := fmt.Sprintf("%d bytes", info.Size())
	if info.Size() == 0 && len(b) > 0 {
		size = "unknown (the filesystem reports 0)"
	}
	reason := "classified binary by its first 512 bytes"
	switch {
	case view == "hex":
		reason = "hex view requested"
	case !class.binary:
		reason = "classified text by its first 512 bytes, but this window holds NUL or invalid UTF-8"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "[%s; detected type %s; size %s; showing bytes %d-%d as hex, 16 per line]\n", reason, class.kind, size, offset, offset+int64(len(window)))
	out.WriteString(hexDump(window, offset))
	if int64(len(b)) > limit {
		fmt.Fprintf(&out, "[capture truncated; continue with offset %d]", offset+int64(len(window)))
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}

// editGuard refuses an edit of a binary-classified file unless the call
// declares allow_binary, so the intent is recorded in the call.
func editGuard(path string, allowBinary bool) error {
	info, err := statRegular(path)
	if err != nil {
		return err
	}
	if allowBinary || info.IsDir() {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	class, err := classifyHead(f)
	if err != nil {
		return err
	}
	if class.binary {
		return fmt.Errorf("file is classified binary (%s) by its first 512 bytes; inspect it with read view:\"hex\" first, then pass allow_binary:true to edit it anyway; file unchanged", class.kind)
	}
	return nil
}
