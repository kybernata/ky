package inline

import "github.com/kybernata/ky/internal/harness"

type privateInputEditor struct {
	request harness.PrivateInputRequest
	edit    editor
	closed  bool
}

// update consumes even late input until an explicit Ctrl+S dismissal. In
// particular, bytes following Enter in the same read never become a message.
func (p *privateInputEditor) update(t *transcript, e *harness.Engine, data []byte, width, height int) bool {
	request := e.PrivateInput()
	if !p.closed && (request == nil || *request != p.request) {
		p.finish(t, "Request ended; no answer sent.")
	}
	if p.closed {
		action := p.edit.feed(data)
		p.edit.draft, p.edit.pos = nil, 0
		return action == 19
	}
	action := p.edit.feed(data)
	p.edit.draw(t, width, height)
	switch action {
	case '\r':
		accepted := e.AnswerPrivateInput(p.request, string(p.edit.draft))
		if accepted {
			p.finish(t, "Delivered to the requesting handler; not an operation-success receipt.")
		} else {
			p.finish(t, "Request ended; no answer sent.")
		}
	case 3, 4:
		p.cancel(t, e)
	}
	return false
}

func (p *privateInputEditor) finish(t *transcript, message string) {
	p.edit = editor{masked: true}
	p.closed = true
	t.write("\r\x1b[J" + message + "\nCtrl+S returns to your unchanged conversation draft.\n")
}

func (p *privateInputEditor) cancel(t *transcript, e *harness.Engine) {
	if !p.closed {
		e.CancelPrivateInput(p.request)
		p.finish(t, "Private input canceled.")
	}
}
