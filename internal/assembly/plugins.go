package assembly

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/internal/harness"
)

type diagnosticWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *diagnosticWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

type pluginHost struct {
	mu        sync.Mutex
	ctx       context.Context
	engine    *harness.Engine
	execution application.Execution
	sequence  uint64
	feeds     []*stateFeed
}

type stateFeed struct {
	host        *pluginHost
	wake        chan struct{}
	initialized bool
	pending     *application.Snapshot
	lost        bool
	resync      bool
	closed      bool
	last        application.Cursor
}

func detachedExecution(e application.Execution) application.Execution {
	e.Resume.Args = append([]string(nil), e.Resume.Args...)
	return e
}

func (h *pluginHost) snapshotLocked() *application.Snapshot {
	s := h.engine.State()
	h.sequence++
	return &application.Snapshot{
		Execution: detachedExecution(h.execution),
		Through:   application.Cursor(fmt.Sprintf("%s:%d", s.Execution, h.sequence)),
		State: application.StateView{
			Active: s.Active, CompactionActive: s.Compaction.Status == "active",
			Phase: s.Phase, Held: s.HoldReason != "", HasLastError: s.LastError != "",
			Title: s.Session.Title.Value, TitleRevision: s.Session.Title.Revision,
			Model: s.Session.Model, Provider: s.Session.Provider,
		},
	}
}

func (f *stateFeed) Next(ctx context.Context) (application.Update, error) {
	for {
		if err := ctx.Err(); err != nil {
			return application.Update{}, err
		}
		if err := f.host.ctx.Err(); err != nil {
			return application.Update{}, err
		}
		f.host.mu.Lock()
		switch {
		case !f.initialized || f.resync:
			f.initialized, f.resync, f.lost = true, false, false
			f.pending = nil
			s := f.host.snapshotLocked()
			f.last = s.Through
			f.host.mu.Unlock()
			return application.Update{Snapshot: s}, nil
		case f.lost:
			f.resync = true
			gap := &application.Gap{After: f.last}
			f.host.mu.Unlock()
			return application.Update{Gap: gap}, nil
		case f.pending != nil:
			s := f.pending
			f.pending, f.last = nil, s.Through
			f.host.mu.Unlock()
			return application.Update{Snapshot: s}, nil
		}
		f.host.mu.Unlock()
		select {
		case <-ctx.Done():
			return application.Update{}, ctx.Err()
		case <-f.host.ctx.Done():
			return application.Update{}, f.host.ctx.Err()
		case <-f.wake:
		}
	}
}

// startPlugins calls no arbitrary code under the scheduler/publication locks.
// Inactive plugins receive no feed, sampler or observer goroutine.
func startPlugins(parent context.Context, e *harness.Engine, execution application.Execution, plugins []application.Plugin, stderr io.Writer) (func(), error) {
	seen := make(map[string]bool)
	for _, p := range plugins {
		if p.Name == "" || p.Start == nil || seen[p.Name] {
			return nil, errors.New("plugins require unique names and a Start function")
		}
		seen[p.Name] = true
	}
	ctx, cancel := context.WithCancel(parent)
	host := &pluginHost{ctx: ctx, engine: e, execution: execution}
	type attached struct {
		name string
		application.Observer
	}
	var observers []attached
	for _, p := range plugins {
		input := detachedExecution(execution)
		input.ReportStatus = func(s application.IntegrationStatus) { e.ReportIntegration(p.Name, s) }
		o, err := p.Start(ctx, input)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "%s: plugin %s unavailable: %v\n", execution.Application, p.Name, err)
			continue
		}
		observers = append(observers, attached{p.Name, o})
		if o.Run != nil {
			host.feeds = append(host.feeds, &stateFeed{host: host, wake: make(chan struct{}, 1)})
		}
	}
	var workers sync.WaitGroup
	if len(host.feeds) > 0 {
		workers.Go(func() {
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					host.mu.Lock()
					var sample *application.Snapshot
					active := false
					for _, f := range host.feeds {
						if f.closed {
							continue
						}
						active = true
						if !f.initialized {
							continue
						}
						if sample == nil {
							sample = host.snapshotLocked()
						}
						detached := *sample
						detached.Execution = detachedExecution(sample.Execution)
						f.lost = f.lost || f.pending != nil
						f.pending = &detached
						select {
						case f.wake <- struct{}{}:
						default:
						}
					}
					host.mu.Unlock()
					if !active {
						return
					}
				}
			}
		})
	}
	index := 0
	for _, o := range observers {
		if o.Run == nil {
			continue
		}
		f := host.feeds[index]
		index++
		workers.Go(func() {
			defer func() {
				host.mu.Lock()
				f.closed = true
				host.mu.Unlock()
			}()
			if err := o.Run(ctx, f); err != nil && !errors.Is(err, context.Canceled) {
				_, _ = fmt.Fprintf(stderr, "%s: plugin %s observation stopped: %v\n", execution.Application, o.name, err)
			}
		})
	}
	return func() {
		cancel()
		workers.Wait()
		for i := len(observers) - 1; i >= 0; i-- {
			if release := observers[i].Close; release != nil {
				cleanup, stop := context.WithTimeout(context.Background(), time.Second)
				if err := release(cleanup); err != nil {
					_, _ = fmt.Fprintf(stderr, "%s: plugin %s cleanup: %v\n", execution.Application, observers[i].name, err)
				}
				stop()
			}
		}
	}, nil
}
