package inline

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"
)

// editor owns only the current prompt, in ordinary scrollback. Incomplete keys
// and paste delimiters survive read boundaries; paste contents are never keys.
type editor struct {
	draft   []rune
	pos     int
	wire    []byte
	pasting bool
	row     int
	masked  bool // Private editor only; never used for the conversation draft.
}

func (e *editor) insert(text string) {
	r := []rune(text)
	e.draft = append(e.draft[:e.pos], append(r, e.draft[e.pos:]...)...)
	e.pos += len(r)
}

// feed stops at one action, retaining later bytes for the next prompt. Actions
// are Enter, exit, interrupt, compaction and queue; none can be produced by a
// paste.
func (e *editor) feed(data []byte) byte {
	e.wire = append(e.wire, data...)
	for len(e.wire) > 0 {
		if e.pasting {
			end := bytes.Index(e.wire, []byte("\x1b[201~"))
			if end < 0 {
				return 0
			}
			text := string(e.wire[:end])
			if !e.masked {
				text = clean(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"))
			}
			e.insert(text) // Masked input preserves pasted text without echoing it.
			e.wire, e.pasting = e.wire[end+6:], false
			continue
		}
		b := e.wire[0]
		if b == 27 {
			if len(e.wire) < 2 {
				return 0
			}
			if e.wire[1] == '\r' || e.wire[1] == '\n' {
				e.insert("\n") // Alt+Enter, including legacy terminals.
				e.wire = e.wire[2:]
				continue
			}
			if e.wire[1] == '[' || e.wire[1] == 'O' {
				end := 2
				for end < len(e.wire) && (e.wire[end] < 0x40 || e.wire[end] > 0x7e) {
					end++
				}
				if end == len(e.wire) {
					return 0
				}
				key := string(e.wire[2 : end+1])
				e.wire = e.wire[end+1:]
				switch key {
				case "200~":
					e.pasting = true
				case "D":
					if e.pos > 0 {
						e.pos--
					}
				case "C":
					if e.pos < len(e.draft) {
						e.pos++
					}
				case "H", "1~", "7~":
					e.pos = 0
				case "F", "4~", "8~":
					e.pos = len(e.draft)
				case "3~":
					if e.pos < len(e.draft) {
						e.draft = append(e.draft[:e.pos], e.draft[e.pos+1:]...)
					}
				default:
					// Kitty/CSI-u and xterm modifyOtherKeys encode modifiers.
					// Ignore releases; Shift or Alt modifies Enter into newline.
					var code, mods int
					if strings.HasSuffix(key, "u") {
						parts := strings.Split(strings.TrimSuffix(key, "u"), ";")
						code, _ = strconv.Atoi(parts[0])
						mods = 1
						if len(parts) > 1 {
							m := strings.Split(parts[1], ":")
							mods, _ = strconv.Atoi(m[0])
							if len(m) > 1 && m[1] == "3" {
								continue
							}
						}
					} else if strings.HasPrefix(key, "27;") && strings.HasSuffix(key, "~") {
						parts := strings.Split(strings.TrimSuffix(key, "~"), ";")
						if len(parts) == 3 {
							mods, _ = strconv.Atoi(parts[1])
							code, _ = strconv.Atoi(parts[2])
						}
					}
					if code == 13 {
						switch mods {
						case 2, 3, 4:
							e.insert("\n")
						case 1:
							return '\r'
						}
					} else if mods == 1 || mods == 5 {
						if mods == 5 {
							code &= 31 // Encoded Ctrl+C/D/J/A/E/\.
						}
						if action := e.key(rune(code)); action != 0 {
							return action
						}
					}
				}
				continue
			}
			e.wire = e.wire[2:] // An unsupported Alt key is not draft text.
			continue
		}
		if !utf8.FullRune(e.wire) {
			return 0
		}
		r, size := utf8.DecodeRune(e.wire)
		e.wire = e.wire[size:]
		if action := e.key(r); action != 0 {
			return action
		}
	}
	return 0
}

func (e *editor) key(r rune) byte {
	switch r {
	case '\r', 3, 19, 28, 24:
		return byte(r)
	case '\n':
		e.insert("\n") // Ctrl+J is distinct from terminal Enter (CR).
	case 4:
		if len(e.draft) == 0 {
			return 4
		}
	case 1:
		e.pos = 0
	case 5:
		e.pos = len(e.draft)
	case 8, 127:
		if e.pos > 0 {
			e.draft = append(e.draft[:e.pos-1], e.draft[e.pos:]...)
			e.pos--
		}
	default:
		if r >= 32 || r == '\t' {
			e.insert(string(r))
		}
	}
	return 0
}

func (e *editor) draw(t *transcript, width, height int) {
	if width < 4 {
		width = 4
	}
	// Explicit wrapping leaves one spare column, avoiding terminal autowrap's
	// deferred-cursor state. Tabs are expanded only on screen, never in input.
	var view strings.Builder
	view.WriteString("> ")
	row, col, cursorRow, cursorCol := 0, 2, 0, 2
	for i, r := range e.draft {
		if e.masked {
			r = '*'
		}
		if r == '\n' {
			view.WriteString("\n")
			row, col = row+1, 0
		} else {
			cells := runewidth.RuneWidth(r)
			text := string(r)
			if r == '\t' {
				cells = 4 - col%4
				text = strings.Repeat(" ", cells)
			}
			if col+cells >= width {
				view.WriteString("\n")
				row, col = row+1, 0
			}
			view.WriteString(text)
			col += cells
		}
		if i+1 == e.pos {
			cursorRow, cursorCol = row, col
		}
	}
	// Only the draft viewport is repainted. A long paste remains intact, but
	// must not move the repaint origin above the screen into older output.
	lines := strings.Split(view.String(), "\n")
	if height < 3 {
		height = 3
	}
	start := max(0, cursorRow-height+2)
	lines = lines[start:min(len(lines), start+height-1)]
	row, cursorRow = len(lines)-1, cursorRow-start
	t.write("\r")
	if e.row > 0 {
		t.write(fmt.Sprintf("\x1b[%dA", e.row))
	}
	t.write("\x1b[J" + strings.Join(lines, "\n"))
	if row > cursorRow {
		t.write(fmt.Sprintf("\x1b[%dA", row-cursorRow))
	}
	t.write("\r")
	if cursorCol > 0 {
		t.write(fmt.Sprintf("\x1b[%dC", cursorCol))
	}
	e.row = cursorRow
}

// MakeRaw disables output newline processing when input/output share a tty.
type terminalWriter struct{ io.Writer }

func (w terminalWriter) Fd() uintptr { return w.Writer.(interface{ Fd() uintptr }).Fd() }

func (w terminalWriter) Write(p []byte) (int, error) {
	_, err := io.WriteString(w.Writer, strings.ReplaceAll(string(p), "\n", "\r\n"))
	if err != nil {
		return 0, err
	}
	return len(p), nil
}
