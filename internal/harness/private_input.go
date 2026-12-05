package harness

import (
	"context"
	"errors"
)

// PrivateInputRequest is local presentation metadata, never part of State,
// history or native protocols. Its identity is assigned by the execution owner.
type PrivateInputRequest struct {
	Target
	ID, RunID, ToolID, Consumer, Prompt string
}

type privateInputResult struct {
	value string
	err   error
}

type pendingPrivateInput struct {
	request PrivateInputRequest
	ctx     context.Context
	callCtx context.Context
	result  chan privateInputResult
}

// SetPrivateInputAvailable is called only by the attached local terminal. No
// endpoint exposes it or the answer methods. Detaching ends an unanswered request.
func (e *Engine) SetPrivateInputAvailable(available bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.privateInputAvailable = available
	if !available && e.privateInput != nil {
		e.privateInput.result <- privateInputResult{err: errors.New("local private input unavailable")}
		e.privateInput = nil
	}
}

func (e *Engine) requestPrivateInput(requestCtx, callCtx context.Context, run, tool, consumer, prompt string) (string, error) {
	ctx, cancel := context.WithCancel(requestCtx)
	defer cancel()
	stop := context.AfterFunc(callCtx, cancel)
	defer stop()
	e.mu.Lock()
	if e.closed || callCtx.Err() != nil || ctx.Err() != nil {
		e.mu.Unlock()
		return "", context.Canceled
	}
	if !e.privateInputAvailable {
		e.mu.Unlock()
		return "", errors.New("local private input unavailable")
	}
	if e.privateInput != nil {
		e.mu.Unlock()
		return "", errors.New("another private input request is pending")
	}
	p := &pendingPrivateInput{
		request: PrivateInputRequest{Target: e.Target, ID: ID(), RunID: run, ToolID: tool, Consumer: consumer, Prompt: prompt},
		ctx:     ctx, callCtx: callCtx, result: make(chan privateInputResult, 1),
	}
	e.privateInput = p
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		if e.privateInput == p {
			e.privateInput = nil
		}
		e.mu.Unlock()
	}()
	select {
	case result := <-p.result:
		return result.value, result.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// PrivateInput snapshots only a live request's non-secret metadata.
func (e *Engine) PrivateInput() *PrivateInputRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.privateInput == nil || e.closed || e.privateInput.ctx.Err() != nil || e.privateInput.callCtx.Err() != nil {
		return nil
	}
	r := e.privateInput.request
	return &r
}

// AnswerPrivateInput delivers once to the exact request, not a conversation's
// latest requester. This is trusted in-process routing, not caller authentication.
func (e *Engine) AnswerPrivateInput(request PrivateInputRequest, value string) bool {
	return e.finishPrivateInput(request, privateInputResult{value: value})
}

// CancelPrivateInput ends only the matching request, leaving other work alone.
func (e *Engine) CancelPrivateInput(request PrivateInputRequest) bool {
	return e.finishPrivateInput(request, privateInputResult{err: context.Canceled})
}

func (e *Engine) finishPrivateInput(request PrivateInputRequest, result privateInputResult) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.privateInput
	if p == nil || p.request != request || e.closed || p.ctx.Err() != nil || p.callCtx.Err() != nil {
		return false
	}
	e.privateInput = nil
	p.result <- result
	return true
}
