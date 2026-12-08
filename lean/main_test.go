package lean_test

import (
	"fmt"
	"os"
	"testing"
)

// TestMain points the XDG state base at a disposable folder, so a normal run
// in any test cannot write a history store or an application registry entry
// under the account's real state folder. A test that needs its own folder
// still sets XDG_STATE_HOME with t.Setenv.
func TestMain(m *testing.M) {
	state, err := os.MkdirTemp("", "ky-test-state-")
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.Setenv("XDG_STATE_HOME", state); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(state)
	os.Exit(code)
}
