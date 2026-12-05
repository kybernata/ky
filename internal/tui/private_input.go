package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// This editor never uses the ordinary textarea, clipboard commands or history.
// After an answer/cancellation it stays modal until explicitly dismissed, so
// delayed paste/key events cannot fall through into the conversation draft.
func (m model) updatePrivateInput(msg tea.Msg) (tea.Model, tea.Cmd) {
	request := m.engine.PrivateInput()
	if m.privateClosed == "" && (request == nil || *request != *m.privateInput) {
		m.privateValue = nil
		m.privateClosed = "Request ended; no answer sent."
	}
	switch msg := msg.(type) {
	case tick:
		return m, tea.Batch(m.reportProgramStatus(), poll())
	case tea.WindowSizeMsg:
		m.width, m.termH = msg.Width, msg.Height
	case tea.MouseWheelMsg:
		switch msg.Button {
		case tea.MouseWheelUp:
			m.privateOffset -= 3
		case tea.MouseWheelDown:
			m.privateOffset += 3
		}
	case tea.KeyPressMsg:
		switch msg.String() {
		case "up":
			m.privateOffset--
		case "down":
			m.privateOffset++
		case "pgup":
			m.privateOffset -= max(1, m.termH-2)
		case "pgdown":
			m.privateOffset += max(1, m.termH-2)
		case "home":
			m.privateOffset = 0
		case "end":
			m.privateOffset = len(m.privateInputRows())
		case "ctrl+q":
			m.privateValue = nil
			return m, tea.Quit
		case "ctrl+s":
			if m.privateClosed != "" {
				m.privateInput, m.privateValue = nil, nil
				m.refresh()
				return m, nil
			}
		case "ctrl+c", "esc":
			if m.privateClosed == "" {
				m.engine.CancelPrivateInput(*m.privateInput)
				m.privateValue = nil
				m.privateClosed = "Private input canceled."
			}
		case "enter":
			if m.privateClosed == "" {
				accepted := m.engine.AnswerPrivateInput(*m.privateInput, string(m.privateValue))
				m.privateValue = nil
				m.privateClosed = "Request ended; no answer sent."
				if accepted {
					m.privateClosed = "Delivered to the requesting handler; not an operation-success receipt."
				}
			}
		case "backspace":
			if len(m.privateValue) > 0 {
				m.privateValue = m.privateValue[:len(m.privateValue)-1]
			}
		case "ctrl+u":
			m.privateValue = nil
		default:
			if m.privateClosed == "" {
				m.privateValue = append(m.privateValue, []rune(msg.Text)...)
			}
		}
	case tea.PasteMsg:
		if m.privateClosed == "" {
			m.privateValue = append(m.privateValue, []rune(msg.Content)...)
		}
	}
	m.privateOffset = min(max(0, m.privateOffset), max(0, len(m.privateInputRows())-max(1, m.termH-1)))
	return m, nil
}

func (m model) privateInputRows() []string {
	rows := []string{
		"PRIVATE INPUT · local, ephemeral",
		"Requester: " + plain(m.privateInput.Consumer),
		"Prompt: " + plain(m.privateInput.Prompt),
		"Trusted handler receives plaintext; this is not a sandbox.",
		"Value: " + strings.Repeat("•", min(len(m.privateValue), 12)),
		"Enter delivers · Esc/Ctrl+C cancels · Ctrl+U clears",
	}
	if m.privateClosed != "" {
		rows[4], rows[5] = m.privateClosed, "Ctrl+S returns to your unchanged conversation draft"
	}
	return strings.Split(ansi.Wrap(strings.ReplaceAll(strings.Join(rows, "\n"), "\t", "    "), max(1, m.width), ""), "\n")
}

func (m model) privateInputView() tea.View {
	rows := m.privateInputRows()
	height := max(1, m.termH-1)
	offset := min(max(0, m.privateOffset), max(0, len(rows)-height))
	end := min(len(rows), offset+height)
	content := strings.Join(rows[offset:end], "\n")
	if m.termH > 1 {
		content += "\n" + ansi.Truncate(fmt.Sprintf("↑/↓ PgUp/PgDn · lines %d–%d/%d", offset+1, end, len(rows)), max(1, m.width), "…")
	}
	v := tea.NewView(content)
	v.AltScreen = true
	return v
}
