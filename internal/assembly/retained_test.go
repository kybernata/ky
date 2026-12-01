package assembly

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/internal/harness"
)

func TestRetainedHistoryOfflineWithoutMigrationOrReplay(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Original schema, without later optional metadata tables. Unmatched tool
	// intent is evidence to read, not an instruction to recover an execution.
	_, err = db.Exec(`CREATE TABLE metadata(key TEXT PRIMARY KEY,value TEXT);
INSERT INTO metadata VALUES('store_id','saved-store');
CREATE TABLE sessions(id TEXT PRIMARY KEY,directory TEXT,model TEXT,created TEXT);
INSERT INTO sessions VALUES('saved-conversation','/selected/work','model','2026-11-01T12:00:00Z');
CREATE TABLE records(sequence INTEGER PRIMARY KEY,session TEXT,run TEXT,kind TEXT,data BLOB);
INSERT INTO records VALUES(2,'saved-conversation','run','tool_start',CAST('{"id":"uncertain-tool"}' AS BLOB));
INSERT INTO records VALUES(9,'saved-conversation','run','future_kind',CAST('{"unknown":"preserved"}' AS BLOB));`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "unused-state")
	t.Setenv("XDG_STATE_HOME", state)
	var out, stderr bytes.Buffer
	spec := application.Spec{Stdout: &out, Stderr: &stderr, Extend: func(application.Services) (application.Extensions, error) {
		t.Fatal("initialized extensions")
		return application.Extensions{}, nil
	}}
	frontend := Frontend{Run: func(context.Context, *harness.Engine, string) error { t.Fatal("created execution"); return nil }}
	for _, conversation := range []string{"", "saved-conversation"} {
		out.Reset()
		args := []string{"retained-history", "--store", dir}
		if conversation != "" {
			args = append(args, "--conversation", conversation)
		}
		if err := Run(context.Background(), args, spec, frontend); err != nil {
			t.Fatal(err)
		}
		var got harness.RetainedSnapshot
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Protocol != "ky-retained-v1" || got.Store != "saved-store" || len(got.Conversations) != 1 || got.Conversations[0].ID != "saved-conversation" {
			t.Fatalf("wrong metadata: %+v", got)
		}
		if conversation != "" && (len(got.Records) != 2 || got.Records[1].Sequence != 9 || string(got.Records[1].Data) != `{"unknown":"preserved"}`) {
			t.Fatalf("lost raw history: %+v", got)
		}
	}
	for _, args := range [][]string{{"retained-history"}, {"retained-history", "--store", "relative"}, {"retained-history", "--store", dir, "--conversation", "missing"}, {"retained-history", "--store", state}} {
		if err := Run(context.Background(), args, spec, frontend); err == nil {
			t.Fatalf("accepted invalid selection: %v", args)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("mutated native database: %v", err)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("created missing store: %v", err)
	}
}

func TestRetainedHistoryReadsCurrentOpenWALStore(t *testing.T) {
	dir := t.TempDir()
	s, err := harness.OpenStore(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	conversation, err := s.Create(t.TempDir(), "selected-model")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(conversation.ID, "old-run", "tool_start", map[string]string{"id": "unknown-outcome"}); err != nil {
		t.Fatal(err)
	}
	owner, err := harness.NewEngine(s, harness.Provider{}, conversation)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()
	owner.StartProgramStatus()
	// Keep the ordinary store connection open: the read must include committed
	// WAL evidence instead of using immutable=1 and silently ignoring it.
	v, err := harness.ReadRetained(context.Background(), dir, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if v.Store != s.ID || len(v.Conversations) != 1 || v.Conversations[0].Title.Revision != conversation.Title.Revision || len(v.Records) != 1 || v.Records[0].Kind != "tool_start" {
		t.Fatalf("lost current metadata or WAL history: %+v", v)
	}
	after, err := s.History(conversation.ID)
	if err != nil || len(after) != 1 || after[0].Sequence != v.Records[0].Sequence {
		t.Fatalf("reading changed original evidence: %v %v", after, err)
	}
	if states := owner.StopProgramStatus(); len(states) != 2 || states[0] != "idle" || states[1] != "clear" || owner.State().Active {
		t.Fatalf("retained read changed the live owner's status: %v", states)
	}
}
