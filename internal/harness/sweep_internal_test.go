package harness

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// discoveryFixture returns a private discovery directory. The sweep's own
// diagnostics go to the shared logger, so they are set aside here to keep the
// test log readable; TestSweepReportsOneLinePerPass checks the reporting.
func discoveryFixture(t *testing.T) string {
	t.Helper()
	previous := log.Writer()
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(previous) })
	dir, err := os.MkdirTemp("", "kyd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// sweepEngine is a real owner: qualifying a recipient compares the live state, so
// fixtures need a genuine engine rather than a hand-written descriptor.
func sweepEngine(t *testing.T) *Engine {
	t.Helper()
	store, err := OpenStore(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	session, err := store.Create(t.TempDir(), "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(store, Provider{}, session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

// TestSweepReportsOneLinePerPass checks the operator-visible half of the cleanup:
// a pass that removes many pairs announces a count once, never one line per pair.
func TestSweepReportsOneLinePerPass(t *testing.T) {
	dir := discoveryFixture(t)
	for _, id := range ids(3) {
		abandonedPair(t, dir, id)
	}
	captured := &bytes.Buffer{}
	previous := log.Writer()
	log.SetOutput(captured)
	defer log.SetOutput(previous)
	if count := sweepStale(dir, time.Now()); count.Removed != 3 {
		t.Fatalf("sweep = %+v, want three removals", count)
	}
	if got := captured.String(); strings.Count(got, "stale") != 1 || !strings.Contains(got, "3 stale entries") {
		t.Fatalf("sweep report = %q, want one line counting three entries", got)
	}
}

// executionID is a syntactically valid execution name derived from a small
// integer. The sweep decides by pattern, so fixtures need real-shaped IDs.
func executionID(i int) string {
	return fmt.Sprintf("%0*x", hex.EncodedLen(idBytes), i)
}

func ids(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = executionID(i + 1)
	}
	return out
}

// publishedPair leaves the shape Listen creates: a socket accepting connections
// and a descriptor naming it.
func publishedPair(t *testing.T, dir, id string) string {
	t.Helper()
	socket := filepath.Join(dir, id+socketExtension)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	writeDescriptor(t, dir, id, socket)
	return socket
}

// abandonedPair leaves what an uncleanly-killed owner leaves behind: a socket
// file nobody listens on and a descriptor naming it.
func abandonedPair(t *testing.T, dir, id string) string {
	t.Helper()
	socket := filepath.Join(dir, id+socketExtension)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	// Go removes a Unix socket file when its listener closes. An owner that died
	// without closing left the file behind, so keep it to reproduce that state.
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	writeDescriptor(t, dir, id, socket)
	return socket
}

// orphanSocketFile leaves a refused socket with no descriptor at all.
func orphanSocketFile(t *testing.T, dir, id string) string {
	t.Helper()
	socket := filepath.Join(dir, id+socketExtension)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	t.Cleanup(func() { _ = listener.Close() })
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return socket
}

func writeDescriptor(t *testing.T, dir, id, socket string) string {
	t.Helper()
	descriptor := filepath.Join(dir, id+descriptorExtension)
	b, err := json.Marshal(struct {
		Protocol  string   `json:"protocol"`
		Protocols []string `json:"protocols"`
		Socket    string   `json:"socket"`
		PID       int      `json:"pid"`
	}{Protocol: "ky-local-v1", Protocols: []string{"ky-local-v1", "ky-local-v2"}, Socket: socket, PID: os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(descriptor, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return descriptor
}

func writeRaw(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func age(t *testing.T, path string, since time.Duration) {
	t.Helper()
	when := time.Now().Add(-since)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func mustExist(t *testing.T, path string, want bool) {
	t.Helper()
	_, err := os.Lstat(path)
	if got := err == nil; got != want {
		t.Fatalf("%s exists = %v, want %v (err %v)", filepath.Base(path), got, want, err)
	}
}

func TestSweepKeepsLiveOwnerAndRemovesAbandonedPair(t *testing.T) {
	id := ids(2)
	dir := discoveryFixture(t)
	liveSocket := publishedPair(t, dir, id[0])
	deadSocket := abandonedPair(t, dir, id[1])

	if count := sweepStale(dir, time.Now()); count.Removed != 1 || count.Capped {
		t.Fatalf("sweep = %+v, want one removal", count)
	}

	mustExist(t, liveSocket, true)
	mustExist(t, filepath.Join(dir, id[0]+descriptorExtension), true)
	mustExist(t, deadSocket, false)
	mustExist(t, filepath.Join(dir, id[1]+descriptorExtension), false)

	// A second pass has nothing left to remove, so a reader never re-does it.
	if count := sweepStale(dir, time.Now()); count.Removed != 0 {
		t.Fatalf("second sweep = %+v, want nothing removed", count)
	}
}

func TestSweepRemovesDescriptorWhoseSocketIsGone(t *testing.T) {
	id := ids(1)
	dir := discoveryFixture(t)
	descriptor := writeDescriptor(t, dir, id[0], filepath.Join(dir, id[0]+socketExtension))

	if count := sweepStale(dir, time.Now()); count.Removed != 1 {
		t.Fatalf("sweep = %+v, want one removal", count)
	}
	mustExist(t, descriptor, false)
	mustExist(t, filepath.Join(dir, id[0]+socketExtension), false)
}

// An owner between net.Listen and the descriptor rename legitimately has a
// socket with no descriptor, and one that is listening must survive even if it
// looks old. Age plus a refused connection is what makes an orphan debris.
func TestSweepOrphanSocketNeedsAgeAndRefusal(t *testing.T) {
	id := ids(3)
	dir := discoveryFixture(t)
	young := orphanSocketFile(t, dir, id[0])
	old := orphanSocketFile(t, dir, id[1])
	age(t, old, sweepGrace+time.Minute)
	listening := publishedSocketFile(t, dir, id[2])
	age(t, listening, sweepGrace+time.Hour)

	if count := sweepStale(dir, time.Now()); count.Removed != 1 {
		t.Fatalf("sweep = %+v, want only the aged refused orphan", count)
	}
	mustExist(t, young, true)
	mustExist(t, old, false)
	mustExist(t, listening, true)
}

func publishedSocketFile(t *testing.T, dir, id string) string {
	t.Helper()
	socket := filepath.Join(dir, id+socketExtension)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return socket
}

// Nothing the sweep did not create, and nothing whose evidence is incomplete,
// is ever removed.
func TestSweepIgnoresEverythingItDidNotCreate(t *testing.T) {
	id := ids(16)
	dir := discoveryFixture(t)
	outside, err := os.MkdirTemp("", "kyo-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(outside) }()

	// Names that are not execution IDs, in each shape.
	for _, name := range []string{"notes.json", "not-an-id.json", strings.Repeat("A", 24) + ".json", strings.Repeat("0", 23) + ".sock", ".json", ".sock", id[0] + ".JSON"} {
		writeRaw(t, dir, name, "{}")
	}
	// A directory and a plain file wearing a socket name.
	if err := os.Mkdir(filepath.Join(dir, id[1]+socketExtension), 0o700); err != nil {
		t.Fatal(err)
	}
	writeRaw(t, dir, id[2]+socketExtension, "not a socket")
	// A directory wearing a descriptor name.
	if err := os.Mkdir(filepath.Join(dir, id[3]+descriptorExtension), 0o700); err != nil {
		t.Fatal(err)
	}
	// A symlink in descriptor shape, pointing at a file that must survive.
	victim := writeRaw(t, outside, "victim.json", "{}")
	link := filepath.Join(dir, id[4]+descriptorExtension)
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	// A symlink in socket shape pointing outside the directory.
	victimSocket := filepath.Join(outside, "victim.sock")
	if l, err := net.Listen("unix", victimSocket); err == nil {
		defer func() { _ = l.Close() }()
	}
	if err := os.Symlink(victimSocket, filepath.Join(dir, id[5]+socketExtension)); err != nil {
		t.Fatal(err)
	}
	// A refused orphan socket whose descriptor is only a symlink: a symlink is
	// never evidence, so neither half of the name may be touched.
	abandonedPair(t, dir, id[6])
	descriptor := filepath.Join(dir, id[6]+descriptorExtension)
	if err := os.Remove(descriptor); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, descriptor); err != nil {
		t.Fatal(err)
	}
	// Descriptors whose socket field is not the path their own name implies.
	writeDescriptor(t, dir, id[7], filepath.Join(outside, id[7]+socketExtension))
	writeDescriptor(t, dir, id[8], filepath.Join(dir, id[9]+socketExtension))
	writeRaw(t, dir, id[10]+descriptorExtension, `{"socket":`)
	writeRaw(t, dir, id[11]+descriptorExtension, `{"socket":""}`)
	// A young temporary descriptor: a starting owner is mid-publish.
	writeRaw(t, dir, id[12]+temporaryExtension, "{}")
	// Valid descriptors whose implied socket path holds something other than a
	// socket. Connecting to each of these is refused, but a refusal from a file,
	// a directory or a link is not a dead owner's socket.
	writeDescriptor(t, dir, id[13], filepath.Join(dir, id[13]+socketExtension))
	writeRaw(t, dir, id[13]+socketExtension, "not a socket")
	writeDescriptor(t, dir, id[14], filepath.Join(dir, id[14]+socketExtension))
	if err := os.Mkdir(filepath.Join(dir, id[14]+socketExtension), 0o700); err != nil {
		t.Fatal(err)
	}
	writeDescriptor(t, dir, id[15], filepath.Join(dir, id[15]+socketExtension))
	if err := os.Symlink(victim, filepath.Join(dir, id[15]+socketExtension)); err != nil {
		t.Fatal(err)
	}

	before := time.Now()
	count := sweepStale(dir, before)
	if count.Removed != 0 {
		t.Fatalf("sweep removed %d entries, want none", count.Removed)
	}
	for _, name := range []string{
		"notes.json", "not-an-id.json", strings.Repeat("A", 24) + ".json", strings.Repeat("0", 23) + ".sock", ".json", ".sock", id[0] + ".JSON",
		id[1] + socketExtension, id[2] + socketExtension, id[3] + descriptorExtension, id[4] + descriptorExtension, id[5] + socketExtension,
		id[6] + descriptorExtension, id[6] + socketExtension, id[7] + descriptorExtension, id[8] + descriptorExtension,
		id[10] + descriptorExtension, id[11] + descriptorExtension, id[12] + temporaryExtension,
		id[13] + descriptorExtension, id[13] + socketExtension, id[14] + descriptorExtension, id[14] + socketExtension,
		id[15] + descriptorExtension, id[15] + socketExtension,
	} {
		mustExist(t, filepath.Join(dir, name), true)
	}
	mustExist(t, victim, true)
}

func TestSweepTakesOnlyExpiredTemporaryDescriptors(t *testing.T) {
	id := ids(2)
	dir := discoveryFixture(t)
	fresh := writeRaw(t, dir, id[0]+temporaryExtension, "{}")
	stale := writeRaw(t, dir, id[1]+temporaryExtension, "{}")
	age(t, stale, sweepGrace+time.Minute)

	if count := sweepStale(dir, time.Now()); count.Removed != 1 {
		t.Fatalf("sweep = %+v, want only the expired temporary", count)
	}
	mustExist(t, fresh, true)
	mustExist(t, stale, false)
}

// A large abandoned backlog must not delay a start: the pass is bounded and the
// remainder waits for a later owner.
func TestSweepIsBounded(t *testing.T) {
	const backlog = 120
	dir := discoveryFixture(t)
	for _, id := range ids(backlog) {
		abandonedPair(t, dir, id)
	}
	entries, budget := sweepEntries, sweepBudget
	sweepEntries, sweepBudget = backlog/2, time.Second
	t.Cleanup(func() { sweepEntries, sweepBudget = entries, budget })

	count := sweepStale(dir, time.Now())
	if !count.Capped || count.Removed != backlog/2 {
		t.Fatalf("sweep = %+v, want a capped half of the backlog", count)
	}
	if count := sweepStale(dir, time.Now()); count.Removed != backlog/2 {
		t.Fatalf("second sweep = %+v, want the rest of the backlog", count)
	}
}

func TestCleanupRuntimeResumesPastLiveEntries(t *testing.T) {
	dir := discoveryFixture(t)
	live := publishedPair(t, dir, executionID(1))
	dead := abandonedPair(t, dir, executionID(2))
	entries := sweepEntries
	sweepEntries = 1
	t.Cleanup(func() { sweepEntries = entries })
	first, err := CleanupRuntime(context.Background(), dir, "")
	if err != nil || !first.Capped || first.Next == "" {
		t.Fatalf("first pass = %+v, %v", first, err)
	}
	second, err := CleanupRuntime(context.Background(), dir, first.Next)
	if err != nil || second.Capped || first.Removed+second.Removed != 1 || second.Next != "" {
		t.Fatalf("resumed pass = %+v, %v", second, err)
	}
	mustExist(t, live, true)
	mustExist(t, dead, false)
	mustExist(t, filepath.Join(dir, executionID(2)+descriptorExtension), false)

	// A completed cycle resets traversal, so a newly abandoned earlier name
	// is not hidden indefinitely by the previous continuation.
	earlier := abandonedPair(t, dir, executionID(0))
	third, err := CleanupRuntime(context.Background(), dir, second.Next)
	if err != nil || !third.Capped {
		t.Fatalf("next cycle = %+v, %v", third, err)
	}
	fourth, err := CleanupRuntime(context.Background(), dir, third.Next)
	if err != nil || fourth.Capped || third.Removed+fourth.Removed != 1 {
		t.Fatalf("resumed next cycle = %+v, %v", fourth, err)
	}
	mustExist(t, earlier, false)
}

func TestCleanupRuntimeBoundsForeignEnumerationAndResumes(t *testing.T) {
	dir := discoveryFixture(t)
	for i := range 256 {
		writeRaw(t, dir, fmt.Sprintf("unrelated-%03d-%s", i, strings.Repeat("x", 180)), "keep")
	}
	limit := sweepReadBytes
	sweepReadBytes = sweepReadBuffer
	t.Cleanup(func() { sweepReadBytes = limit })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stopped, err := CleanupRuntime(ctx, dir, "")
	if err != nil || !stopped.Capped || stopped.ReadBytes != 0 {
		t.Fatalf("cancelled enumeration = %+v, %v", stopped, err)
	}
	after := stopped.Next
	passes := 0
	for {
		result, err := CleanupRuntime(context.Background(), dir, after)
		if err != nil || result.ReadBytes > sweepReadBuffer || result.Removed != 0 {
			t.Fatalf("enumeration pass = %+v, %v", result, err)
		}
		passes++
		if !result.Capped {
			if result.Next != "" {
				t.Fatal("completed enumeration retained a cursor")
			}
			break
		}
		if result.Next == "" || result.Next == after || passes > 32 {
			t.Fatalf("foreign enumeration made no bounded progress after %d passes", passes)
		}
		after = result.Next
	}
	if passes < 2 {
		t.Fatal("foreign-only directory bypassed enumeration budget")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 256 {
		t.Fatalf("foreign files changed: %d, %v", len(entries), err)
	}
	// Delete across several directory buffers. Resuming must neither reread
	// the foreign prefix nor skip native entries as earlier names disappear.
	for _, id := range ids(100) {
		writeDescriptor(t, dir, id, impliedSocket(dir, id))
	}
	after, removed := "", 0
	for pass := 0; ; pass++ {
		result, err := CleanupRuntime(context.Background(), dir, after)
		if err != nil || result.ReadBytes > sweepReadBuffer || pass > 40 {
			t.Fatalf("multi-buffer deletion = %+v, %v", result, err)
		}
		removed += result.Removed
		if !result.Capped {
			break
		}
		after = result.Next
	}
	if removed != 100 {
		t.Fatalf("resumed deletion removed %d descriptors, want all 100", removed)
	}
}

func TestCleanupRuntimeRevalidatesPendingNamesAndRoot(t *testing.T) {
	dir := discoveryFixture(t)
	for _, id := range ids(20) {
		writeDescriptor(t, dir, id, impliedSocket(dir, id))
	}
	limit := sweepEntries
	sweepEntries = 1
	t.Cleanup(func() { sweepEntries = limit })
	first, err := CleanupRuntime(context.Background(), dir, "")
	if err != nil || !first.Capped || first.Removed != 1 {
		t.Fatalf("initial capped pass = %+v, %v", first, err)
	}
	remaining, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	liveID := strings.TrimSuffix(remaining[0].Name(), descriptorExtension)
	live := publishedPair(t, dir, liveID)
	malformed := filepath.Join(dir, remaining[1].Name())
	if err := os.WriteFile(malformed, []byte("changed after enumeration"), 0o600); err != nil {
		t.Fatal(err)
	}
	after, removed := first.Next, first.Removed
	for pass := 0; ; pass++ {
		result, err := CleanupRuntime(context.Background(), dir, after)
		if err != nil || pass > 24 {
			t.Fatalf("pending traversal failed: %+v, %v", result, err)
		}
		encoded, err := json.Marshal(result)
		if err != nil || len(encoded) >= 16<<10 {
			t.Fatalf("maintenance response exceeded Edge output bound: %d, %v", len(encoded), err)
		}
		removed += result.Removed
		if !result.Capped {
			break
		}
		after = result.Next
	}
	if removed != 18 {
		t.Fatalf("removed %d entries, want 18 dead descriptors", removed)
	}
	mustExist(t, live, true)
	mustExist(t, filepath.Join(dir, liveID+descriptorExtension), true)
	if b, err := os.ReadFile(malformed); err != nil || string(b) != "changed after enumeration" {
		t.Fatalf("changed descriptor was not preserved: %q, %v", b, err)
	}

	// A cursor from the old directory must not skip entries in its replacement.
	old := dir + "-old"
	if err := os.Rename(dir, old); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(old) })
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	newDescriptor := writeDescriptor(t, dir, executionID(100), impliedSocket(dir, executionID(100)))
	result, err := CleanupRuntime(context.Background(), dir, first.Next)
	if err != nil || result.Capped || result.Removed != 1 {
		t.Fatalf("replaced root did not reset cursor: %+v, %v", result, err)
	}
	mustExist(t, newDescriptor, false)
}

// The pair an owner leaves behind must be gone by the time the next owner's
// descriptor appears, and a clean close must remove exactly its own pair.
func TestListenSweepsBeforePublishing(t *testing.T) {
	id := ids(2)
	dir := discoveryFixture(t)
	abandoned := abandonedPair(t, dir, id[0])
	liveSocket := publishedPair(t, dir, id[1])

	e := sweepEngine(t)
	n, err := Listen(e, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Close() }()

	mustExist(t, abandoned, false)
	mustExist(t, filepath.Join(dir, id[0]+descriptorExtension), false)
	mustExist(t, liveSocket, true)
	mustExist(t, n.Descriptor, true)
	mustExist(t, n.Socket, true)

	if err := n.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	mustExist(t, n.Descriptor, false)
	mustExist(t, n.Socket, false)
	mustExist(t, liveSocket, true)
}

// A discovery read is the other place a pair is proved dead, since qualifying a
// recipient already dials its socket. It must prune what it proves and keep
// everything else, so a long-lived owner does not keep re-reading an abandoned
// descriptor until its next start.
func TestListRecipientsPrunesThePairItProvesDead(t *testing.T) {
	dir := discoveryFixture(t)
	id := ids(3)
	// Listen's own sweep removes this pair, so it shows only that a discovery
	// read does not resurrect it.
	abandoned := abandonedPair(t, dir, id[0])
	e := sweepEngine(t)
	n, err := Listen(e, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Close() }()
	// A descriptor with no socket behind it, written after Listen so the startup
	// sweep cannot be what removes it: only ListRecipients can prune this one.
	dead := writeDescriptor(t, dir, id[1], filepath.Join(dir, id[1]+socketExtension))
	// And a refused pair written after Listen, which the read must prune too.
	refused := abandonedPair(t, dir, id[2])
	orphans := orphanSocketFile(t, dir, executionID(4))

	items, err := ListRecipients(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Target != e.Target {
		t.Fatalf("recipients = %+v, want only the live owner %v", items, e.Target)
	}
	mustExist(t, abandoned, false)
	mustExist(t, filepath.Join(dir, id[0]+descriptorExtension), false)
	mustExist(t, dead, false)
	mustExist(t, refused, false)
	mustExist(t, filepath.Join(dir, id[2]+descriptorExtension), false)
	mustExist(t, orphans, true)
	mustExist(t, n.Descriptor, true)
	mustExist(t, n.Socket, true)
}

// A discovery read prunes on the sweep's evidence only. A descriptor that is a
// symlink, or whose implied socket path is not a socket, is skipped as a
// recipient but left exactly where it is.
func TestListRecipientsKeepsWhatItCannotProveDead(t *testing.T) {
	id := ids(3)
	dir := discoveryFixture(t)
	outside, err := os.MkdirTemp("", "kyo-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(outside) }()

	// A plain file at the implied socket path: dialing it is refused.
	plain := writeDescriptor(t, dir, id[0], filepath.Join(dir, id[0]+socketExtension))
	plainSocket := writeRaw(t, dir, id[0]+socketExtension, "not a socket")
	// A symlinked descriptor whose implied socket is a refused socket file.
	refusedSocket := orphanSocketFile(t, dir, id[1])
	target := writeDescriptor(t, outside, id[1], refusedSocket)
	link := filepath.Join(dir, id[1]+descriptorExtension)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	// A symlink at the implied socket path, pointing at a file outside.
	linked := writeDescriptor(t, dir, id[2], filepath.Join(dir, id[2]+socketExtension))
	victim := writeRaw(t, outside, "victim", "keep")
	if err := os.Symlink(victim, filepath.Join(dir, id[2]+socketExtension)); err != nil {
		t.Fatal(err)
	}

	items, err := ListRecipients(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("recipients = %+v, want none", items)
	}
	for _, path := range []string{plain, plainSocket, link, refusedSocket, target, linked, filepath.Join(dir, id[2]+socketExtension), victim} {
		mustExist(t, path, true)
	}
}

func TestDiscoveryNameClassifiesOnlyKyShapes(t *testing.T) {
	id := ids(1)[0]
	for _, tc := range []struct {
		base string
		want string
		kind nameKind
	}{
		{id + descriptorExtension, id, nameDescriptor},
		{id + socketExtension, id, nameSocket},
		{id + temporaryExtension, id, nameTemporary},
		{"history.json", "", nameForeign},
		{".json", "", nameForeign},
		{".sock", "", nameForeign},
		{"ABCDEF0123456789ABCDEF01.json", "", nameForeign},
		{id + ".JSON", "", nameForeign},
		{id, "", nameForeign},
		{"00000000000000000000000.json", "", nameForeign},
		{"0000000000000000000000011.json", "", nameForeign},
	} {
		got, kind := discoveryName(tc.base)
		if got != tc.want || kind != tc.kind {
			t.Errorf("discoveryName(%q) = %q, %v; want %q, %v", tc.base, got, kind, tc.want, tc.kind)
		}
	}
}
