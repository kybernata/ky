package tui

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kybernata/ky/internal/harness"
)

// TestMain keeps native discovery out of the developer's own runtime directory.
//
// Every ky owner publishes one descriptor and one socket wherever
// XDG_RUNTIME_DIR points, and only that owner's own process may remove them, so a
// test child stopped before it can clean up would add a permanent pair to a
// directory the developer's real owners - and other readers on a timer - scan on
// every pass. Two things follow. The whole test process runs under a private
// XDG_RUNTIME_DIR, so a child inheriting this environment cannot reach the real
// one, and the real directory is then compared against itself: a pair a test left
// behind fails the run instead of quietly accumulating.
//
// A newly-appearing entry is only reported when its own socket refuses
// connections, so an owner the developer genuinely started during the run is not
// mistaken for a leak. That check repeats five lines of the sweep's rule so this
// guard stays independent of what it audits.
func TestMain(m *testing.M) {
	ambient := harness.RuntimeDirectory()
	before, err := directoryNames(ambient)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "tui: cannot audit the developer's discovery directory %s: %v\n", ambient, err)
		os.Exit(1)
	}
	isolated, err := os.MkdirTemp("", "ky-tui-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "tui: %v\n", err)
		os.Exit(1)
	}
	if err := os.Setenv("XDG_RUNTIME_DIR", isolated); err != nil {
		fmt.Fprintf(os.Stderr, "tui: cannot isolate XDG_RUNTIME_DIR: %v\n", err)
		_ = os.RemoveAll(isolated)
		os.Exit(1)
	}
	code := m.Run()
	if leaked := abandonedNames(ambient, before); len(leaked) > 0 {
		fmt.Fprintf(os.Stderr, "tui: %d abandoned native discovery entries were left in %s: %v\n"+
			"start every test child with a private XDG_RUNTIME_DIR and stop it with a signal the owner can clean up after\n",
			len(leaked), ambient, leaked)
		code = 1
	}
	_ = os.RemoveAll(isolated)
	os.Exit(code)
}

func directoryNames(directory string) (map[string]bool, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		names[entry.Name()] = true
	}
	return names, nil
}

// abandonedNames reports the discovery entries that appeared in directory since
// the run began and whose socket proves no owner is behind them.
func abandonedNames(directory string, before map[string]bool) []string {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil
	}
	var leaked []string
	for _, entry := range entries {
		name := entry.Name()
		if before[name] {
			continue
		}
		socket := filepath.Join(directory, name)
		if base := strings.TrimSuffix(name, ".json"); base != name {
			socket = filepath.Join(directory, base+".sock")
		} else if !strings.HasSuffix(name, ".sock") {
			continue
		}
		conn, err := net.DialTimeout("unix", socket, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			continue
		}
		if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, fs.ErrNotExist) {
			leaked = append(leaked, name)
		}
	}
	return leaked
}
