package buildinfo

import (
	"bytes"
	"errors"
	"testing"
)

var testInfo = Info{Name: "ky", Version: "v0.0.0", Commit: "abc1234", Date: "2026-12-02T20:00:00Z"}

const testLine = "ky v0.0.0 (commit abc1234 2026-12-02T20:00:00Z)"

func TestLine(t *testing.T) {
	if got := testInfo.Line(); got != testLine {
		t.Fatalf("Line() = %q, want %q", got, testLine)
	}
	dev := Info{Name: "kyl", Version: "dev", Commit: "unknown", Date: "unknown"}
	if got, want := dev.Line(), "kyl dev (commit unknown unknown)"; got != want {
		t.Fatalf("Line() = %q, want %q", got, want)
	}
}

func TestHandle(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		handled bool
	}{
		{"none", nil, false},
		{"version", []string{"version"}, true},
		{"flag", []string{"--version"}, true},
		{"not first", []string{"-ephemeral", "version"}, false},
		{"prefix only", []string{"versions"}, false},
		{"single dash", []string{"-version"}, false},
		{"other subcommand", []string{"retained-history"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			handled, err := Handle(tc.args, testInfo, &out)
			if err != nil {
				t.Fatal(err)
			}
			if handled != tc.handled {
				t.Fatalf("handled = %v, want %v", handled, tc.handled)
			}
			want := ""
			if tc.handled {
				want = testLine + "\n"
			}
			if out.String() != want {
				t.Fatalf("output = %q, want %q", out.String(), want)
			}
		})
	}
}

func TestHandleExtraArgs(t *testing.T) {
	for _, args := range [][]string{{"version", "extra"}, {"--version", "x"}} {
		var out bytes.Buffer
		handled, err := Handle(args, testInfo, &out)
		if !handled || err == nil || out.Len() != 0 {
			t.Fatalf("%v: handled=%v err=%v out=%q", args, handled, err, out.String())
		}
	}
}

type failWriter struct{ calls int }

func (f *failWriter) Write([]byte) (int, error) { f.calls++; return 0, errors.New("closed") }

func TestHandleWriteError(t *testing.T) {
	for _, arg := range []string{"version", "--version"} {
		w := &failWriter{}
		handled, err := Handle([]string{arg}, testInfo, w)
		if !handled || err == nil {
			t.Fatalf("%s: handled=%v err=%v", arg, handled, err)
		}
		if w.calls != 1 {
			t.Fatalf("%s: %d writes, want 1", arg, w.calls)
		}
	}
}
