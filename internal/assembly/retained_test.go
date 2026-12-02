package assembly

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

func TestRetainedSummariesQualifySelectedHistory(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	// Keep committed records in WAL and use an old store without optional tables.
	_, err = db.Exec(`PRAGMA journal_mode=WAL;
CREATE TABLE metadata(key TEXT PRIMARY KEY,value TEXT);
INSERT INTO metadata VALUES('store_id','selected-store');
CREATE TABLE sessions(id TEXT PRIMARY KEY,directory TEXT,model TEXT,created TEXT);
INSERT INTO sessions VALUES('selected','/selected','model','2026-11-01T12:00:00Z'),
('empty','/selected','model','2026-11-03T12:00:00Z'),
('moved','/elsewhere','model','2026-11-01T12:00:00Z'),
('bad','/selected','model','2026-11-01T12:00:00Z'),
('outside','/elsewhere','model','2026-11-01T12:00:00Z');
CREATE TABLE records(sequence INTEGER PRIMARY KEY,session TEXT,run TEXT,kind TEXT,data BLOB);
INSERT INTO records VALUES(0,'bad','','future_kind',CAST('{}' AS BLOB)),
(3,'outside','','message',CAST('not-json' AS BLOB)),
(5,'moved','','message',CAST('not-json' AS BLOB));`)
	if err != nil {
		t.Fatal(err)
	}
	records := []harness.Record{
		{Sequence: 2, RunID: "one", Kind: "message", Data: json.RawMessage(`{ "role": "user", "content": "A<&\u2028" }`)},
		{Sequence: 7, RunID: "one", Kind: "run", Data: json.RawMessage(`{"ended":"2026-11-02T13:00:00+01:00"}`)},
		{Sequence: 11, Kind: "run", Data: json.RawMessage(`{"ended":"bad-time"}`)},
		{Sequence: 13, Kind: "run", Data: json.RawMessage(`{"ended":"2026-11-03T12:00:00.123456789Z"}`)},
		{Sequence: 19, Kind: "future_kind", Data: json.RawMessage(`{"ended":"2030-01-01T00:00:00Z","unknown":true}`)},
	}
	for _, r := range records {
		if _, err := db.Exec("INSERT INTO records VALUES(?,?,?,?,?)", r.Sequence, "selected", r.RunID, r.Kind, []byte(r.Data)); err != nil {
			t.Fatal(err)
		}
	}
	inventory, err := harness.ReadRetained(context.Background(), dir, "")
	if err != nil || inventory.SummaryProtocol != harness.RetainedSummaryProtocol {
		t.Fatalf("missing summary capability: %+v %v", inventory, err)
	}
	request := harness.RetainedSummaryRequest{Store: "selected-store", Conversations: []harness.RetainedSummaryTarget{
		{ID: "selected", Directory: "/selected"},
		{ID: "empty", Directory: "/selected"},
		{ID: "moved", Directory: "/selected"},
		{ID: "missing", Directory: "/selected"},
		{ID: "bad", Directory: "/selected"},
	}}
	run := func(request harness.RetainedSummaryRequest) (harness.RetainedSnapshot, error) {
		t.Helper()
		input, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		err = retainedHistory(context.Background(), []string{"--store", dir, "--summaries"}, bytes.NewReader(input), &out, &stderr)
		var v harness.RetainedSnapshot
		if err == nil {
			err = json.Unmarshal(out.Bytes(), &v)
		}
		return v, err
	}
	v, err := run(request)
	if err != nil || v.Protocol != harness.RetainedSummaryProtocol || v.Store != request.Store || len(v.Summaries) != 5 || len(v.Records) != 0 || len(v.Conversations) != 0 {
		t.Fatalf("invalid batch: %+v %v", v, err)
	}
	b, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(b)
	first := v.Summaries[0]
	if first.Error != "" || first.Revision != hex.EncodeToString(digest[:]) || first.RunEnded != "2026-11-03T12:00:00.123456789Z" || first.Conversation.ID != "selected" || first.Conversation.Directory != "/selected" {
		t.Fatalf("wrong exact revision or activity: %+v", first)
	}
	if empty := v.Summaries[1]; empty.Error != "" || empty.Revision != "4f53cda18c2baa0c0354bb5f9a3ecbe5ed12ab4d8e11ba873c2f11161202b945" || empty.RunEnded != "" {
		t.Fatalf("empty history was unknown or inherited activity: %+v", empty)
	}
	for i, code := range []string{"target_changed", "target_changed", "invalid_history"} {
		if item := v.Summaries[i+2]; item.Error != code || item.Revision != "" {
			t.Fatalf("bad target qualified: %+v", item)
		}
	}
	// Equal highest sequence cannot hide changed bytes. This is a replacement
	// simulation, not a supported native mutation of immutable history.
	if _, err := db.Exec("UPDATE records SET data=? WHERE sequence=2", []byte(`{"role":"user","content":"replacement"}`)); err != nil {
		t.Fatal(err)
	}
	changed, err := run(request)
	if err != nil || changed.Summaries[0].Revision == first.Revision {
		t.Fatal("same-head replacement reused an old digest")
	}
	request.Store = "other-store"
	if _, err := run(request); err == nil {
		t.Fatal("store replacement accepted")
	}
	request.Store = "selected-store"
	request.Conversations = append(request.Conversations, request.Conversations[0])
	if _, err := run(request); err == nil {
		t.Fatal("duplicate targets accepted")
	}
}
