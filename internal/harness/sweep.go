package harness

import (
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"log"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// A foreground owner publishes one <execution>.json descriptor and one
// <execution>.sock in the shared discovery directory. A clean exit removes both;
// an exit that cannot run Native.Close - SIGKILL, a crash, a signal the process
// does not handle - leaves the pair behind, and nothing removed it later, so
// every reader paid for every stale pair on every pass. Only an owner may delete
// another owner's files, so an owner sweeps the directory for provably dead pairs
// before it publishes its own, and a discovery read may prune a pair it has just
// proved dead.
const (
	// sweepDialTimeout bounds one probe of a named socket. A refused or absent
	// socket answers at once; only a wedged listener waits this long, and a
	// timeout is uncertainty, which keeps the entry.
	sweepDialTimeout = 100 * time.Millisecond
	// sweepGrace protects a starting owner between net.Listen and the descriptor
	// rename: a young orphan socket or temporary file is in flight, not
	// abandoned.
	sweepGrace = time.Minute
)

// sweepEntries and sweepBudget cap one sweep pass, so an operator's backlog
// cannot delay a start. Whatever is left goes to the next owner. They are
// variables only so a test can force the bounded path without building a backlog
// large enough to hit a real one.
var (
	sweepEntries = 4096
	sweepBudget  = 2 * time.Second
)

// The discovery name shapes. The execution ID is the base name, so a pair is
// recognizable without trusting a descriptor's contents.
const (
	descriptorExtension = ".json"
	socketExtension     = ".sock"
	temporaryExtension  = descriptorExtension + ".tmp"
)

// sweepCount is what one cleanup pass removed.
type sweepCount struct {
	// Removed counts deleted pairs, orphan sockets and stale temporary files.
	Removed int
	// Capped records that the pass stopped on its own budget, so provably dead
	// entries may remain for a later start.
	Capped bool
}

// sweepStale removes the discovery entries in directory whose owner is gone,
// logging one line when it removed anything.
//
// A descriptor is dead when the socket it names is exactly the one its own base
// name implies and that socket refuses connections or no longer exists: Listen
// publishes a descriptor only after the socket is listening, so a live owner can
// never have a descriptor that refuses. An orphan socket is dead only when it also
// refuses connections and is older than the grace period, because a starting owner
// legitimately has a socket before it has a descriptor.
//
// Nothing else is touched. A name that is not an execution ID, a symlink, any
// other file type, a descriptor that cannot be read or parsed, a socket field
// other than the implied path and any uncertain dial outcome all stay exactly
// where they are. A process ID is never proof, because process IDs are reused.
//
// now decides age while the wall clock only bounds the pass, so a test can age an
// entry without waiting through the grace period.
func sweepStale(directory string, now time.Time) sweepCount {
	result, _ := cleanupRuntime(context.Background(), directory, "", now)
	count := sweepCount{Removed: result.Removed, Capped: result.Capped}
	if count.Removed > 0 {
		log.Printf("native discovery: removed %d stale entries in %s", count.Removed, directory)
	}
	return count
}

// ownedSocket returns a descriptor's socket field only when the descriptor is a
// validly named execution's within directory and the field is exactly the path
// that name implies. Listen writes both paths from one join, so a descriptor
// naming anything else - a borrowed, relative, foreign or absent socket - is not
// this directory's to remove and is never evidence of anything.
func ownedSocket(directory, descriptor, socket string) (string, bool) {
	id, kind := discoveryName(filepath.Base(descriptor))
	if kind != nameDescriptor || socket == "" || socket != impliedSocket(directory, id) {
		return "", false
	}
	return socket, true
}

// impliedSocket is the socket path an execution name in directory owns.
func impliedSocket(directory, id string) string {
	return filepath.Join(directory, id+socketExtension)
}

// staleDial reports whether a dial outcome - a sweep probe's refusal or a
// discovery request's own transport error - proves nothing is listening. One rule,
// used both by the sweep and by a discovery read that prunes.
func staleDial(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, fs.ErrNotExist)
}

// nameKind is which discovery shape a base name has.
type nameKind int8

const (
	nameForeign nameKind = iota
	nameDescriptor
	nameSocket
	nameTemporary
)

// discoveryName splits a base name into its execution ID and shape. An empty ID
// with nameForeign means the name is not one ky created, so nothing here may
// consider it: a suffix alone is not a discovery entry, and neither is a
// descriptor-shaped file whose name is not an execution ID.
func discoveryName(base string) (string, nameKind) {
	switch {
	case strings.HasSuffix(base, temporaryExtension):
		return shaped(strings.TrimSuffix(base, temporaryExtension), nameTemporary)
	case strings.HasSuffix(base, descriptorExtension):
		return shaped(strings.TrimSuffix(base, descriptorExtension), nameDescriptor)
	case strings.HasSuffix(base, socketExtension):
		return shaped(strings.TrimSuffix(base, socketExtension), nameSocket)
	}
	return "", nameForeign
}

// shaped accepts exactly the names ID generates: lowercase hex of the fixed
// width. Anything else is not a candidate for deletion.
func shaped(id string, kind nameKind) (string, nameKind) {
	if len(id) != hex.EncodedLen(idBytes) {
		return "", nameForeign
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", nameForeign
		}
	}
	return id, kind
}

// expired reports whether an entry is old enough to be abandoned rather than in
// flight.
func expired(modified, now time.Time) bool { return now.Sub(modified) >= sweepGrace }
