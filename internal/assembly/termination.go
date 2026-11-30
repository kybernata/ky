package assembly

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// terminationSignals are the requests to stop that would otherwise end the
// process before any deferred cleanup could run. SIGHUP is what a closed terminal
// window or Herdr pane sends; SIGTERM is what a supervisor sends.
//
// SIGINT is deliberately absent. The full terminal reads Ctrl-C as a key, the
// inline terminal turns it into an interrupt of active work, and headless owns its
// own SIGINT handling, so nothing here changes what Ctrl-C does.
var terminationSignals = []os.Signal{syscall.SIGTERM, syscall.SIGHUP}

// termination turns a request to stop into caller cancellation. A frontend
// returns, so Run's deferred cleanup - plugin join, native listener close, store
// release - runs on the same orderly path a Quit key already takes. Without it,
// the process dies wherever the signal landed and leaves its discovery descriptor
// and socket in the shared directory, where they can never be removed by anything
// except an owner and where every later reader pays for them.
//
// One handler covers every frontend, so no frontend has to know discovery exists.
// Cancellation is the only promise: a frontend that ignores its context behaves
// exactly as it does when the caller cancels. Repeat signals are not re-armed and
// SIGKILL remains the forced stop, which the sweep then cleans up after.
type termination struct {
	// ctx is what the frontend runs under.
	ctx context.Context

	handled chan os.Signal
	cancel  context.CancelFunc

	mu sync.Mutex
	// requested holds the signal that asked for this stop, if any.
	requested os.Signal
}

// watchTermination starts handling terminationSignals for one owner. Call release
// when the owner is done, so anything else running in this process keeps its own
// signal behaviour.
func watchTermination(parent context.Context) *termination {
	t := &termination{handled: make(chan os.Signal, 1)}
	t.ctx, t.cancel = context.WithCancel(parent)
	signal.Notify(t.handled, terminationSignals...)
	go func() {
		select {
		case sig := <-t.handled:
			t.mu.Lock()
			t.requested = sig
			t.mu.Unlock()
			t.cancel()
		case <-t.ctx.Done():
		}
	}()
	return t
}

// wasRequested reports whether a termination signal, rather than the caller's own
// cancellation, ended the owner's work. A caller that cancelled keeps its error.
// Only the first request is recorded: later ones are dropped while the owner is
// already unwinding.
func (t *termination) wasRequested() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.requested != nil
}

// release stops handling signals and cancels the owned context.
func (t *termination) release() {
	signal.Stop(t.handled)
	t.cancel()
}
