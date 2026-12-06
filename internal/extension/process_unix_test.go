//go:build unix

package extension_test

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/kybernata/ky/application"
)

func TestOwnedChildAndLauncherShutdown(t *testing.T) {
	for _, launcher := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "launcher"}[launcher], func(t *testing.T) {
			entry, capture := registration(t, "blocked")
			if launcher {
				// Keep a child holding the pipes; TERM makes the shell wait/reap
				// that child before it exits. Host still owns the entire group.
				entry.Connection.Args = append([]string{"-c", `exec 3<&0; trap 'wait; exit' TERM; "$@" <&3 & wait`, "observer-launcher", entry.Connection.Command}, entry.Connection.Args...)
				entry.Connection.Command = "/bin/sh"
			}
			feed := updateFeed{updates: make(chan application.Update, 1), read: make(chan struct{}, 1)}
			feed.updates <- application.Update{Snapshot: &application.Snapshot{}}
			cancel, done := runObserver(t, entry, application.Execution{Directory: t.TempDir()}, feed)
			got := frames(t, capture, 2)
			pid := int(got[0]["pid"].(float64))
			select {
			case <-feed.read:
			case <-time.After(4 * time.Second):
				t.Fatal("observer did not negotiate")
			}
			cancel()
			if err := joined(t, done); !errors.Is(err, context.Canceled) {
				t.Fatalf("shutdown: %v", err)
			}
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("owned observer PID %d still exists after shutdown: %v", pid, err)
			}
		})
	}
}
