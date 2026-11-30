package harness

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// CleanupResult describes one bounded pass, not the health of native owners.
// Next is an opaque progress hint; every candidate is qualified afresh.
type CleanupResult struct {
	Protocol  string `json:"protocol"`
	Removed   int    `json:"removed"`
	Capped    bool   `json:"capped"`
	Next      string `json:"next"`
	Errors    int    `json:"errors"`
	ReadBytes int    `json:"read_bytes"`
}

const sweepReadBuffer = 4096

// Bound enumeration independently of recognized candidates: a directory full
// of unrelated files must yield too. Variable only for bounded-path tests.
var sweepReadBytes = 256 << 10

// A cookie plus the unprocessed native names from one read avoids both a full
// snapshot and replaying an ever-growing directory prefix. It is a progress
// hint, never deletion evidence. Names are qualified again after every resume.
type cleanupCursor struct {
	Device  uint64   `json:"device"`
	Inode   uint64   `json:"inode"`
	Offset  int64    `json:"offset"`
	Pending []string `json:"pending,omitempty"`
}

func (c cleanupCursor) token() string {
	b, _ := json.Marshal(c)
	return "d1:" + base64.RawURLEncoding.EncodeToString(b)
}

func resumeCleanup(after string, root os.FileInfo) cleanupCursor {
	st := root.Sys().(*syscall.Stat_t)
	fresh := cleanupCursor{Device: uint64(st.Dev), Inode: uint64(st.Ino)}
	// Old filename hints, malformed tokens and a replaced root restart a cycle.
	// Never seek or resolve a path taken directly from an unvalidated token.
	if !strings.HasPrefix(after, "d1:") || len(after) > 8192 {
		return fresh
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(after, "d1:"))
	var c cleanupCursor
	if err != nil || json.Unmarshal(b, &c) != nil || c.Device != fresh.Device || c.Inode != fresh.Inode || c.Offset < 0 || len(c.Pending) > 128 {
		return fresh
	}
	for _, name := range c.Pending {
		if _, kind := discoveryName(name); kind == nameForeign {
			return fresh
		}
	}
	return c
}

// CleanupRuntime maintains only discovery entries. It never opens a history
// store, starts an owner or sends native input. Missing directories stay absent.
func CleanupRuntime(ctx context.Context, directory, after string) (CleanupResult, error) {
	return cleanupRuntime(ctx, directory, after, time.Now())
}

func cleanupRuntime(ctx context.Context, directory, after string, now time.Time) (CleanupResult, error) {
	result := CleanupResult{Protocol: "ky-cleanup-v1"}
	if !filepath.IsAbs(directory) {
		return result, fmt.Errorf("absolute discovery directory required")
	}
	// Lstat follows a final directory symlink when given a trailing slash or
	// /.; use the same lexical path for root checks and candidate joins.
	directory = filepath.Clean(directory)
	root, err := os.Lstat(directory)
	if errors.Is(err, fs.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if !root.IsDir() {
		return result, fmt.Errorf("discovery directory must not be a symlink or other file")
	}
	ctx, cancel := context.WithTimeout(ctx, sweepBudget)
	defer cancel()
	f, err := os.Open(directory)
	if err != nil {
		return result, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(root, opened) {
		return result, fmt.Errorf("discovery directory changed during cleanup")
	}
	cursor := resumeCleanup(after, root)
	if _, err := f.Seek(cursor.Offset, io.SeekStart); err != nil {
		return result, err
	}
	var buffer [sweepReadBuffer]byte
	checked := 0
	for {
		if ctx.Err() != nil || len(cursor.Pending) == 0 && result.ReadBytes+sweepReadBuffer > sweepReadBytes {
			result.Capped = true
			result.Next = cursor.token()
			return result, nil
		}
		if len(cursor.Pending) == 0 {
			// ReadDirent exposes the real directory cookie. os.File.ReadDir
			// prefetches names internally, so its kernel offset alone would
			// skip unconsumed names when the next subprocess resumes.
			// Do not shrink the final buffer to a budget remainder: a
			// directory record may not fit, which would produce EINVAL.
			n, err := syscall.ReadDirent(int(f.Fd()), buffer[:])
			if err != nil {
				return result, err
			}
			result.ReadBytes += n
			if n == 0 {
				return result, nil
			}
			cursor.Offset, err = f.Seek(0, io.SeekCurrent)
			if err != nil {
				return result, err
			}
			_, _, names := syscall.ParseDirent(buffer[:n], -1, nil)
			for _, name := range names {
				if _, kind := discoveryName(name); kind != nameForeign {
					cursor.Pending = append(cursor.Pending, name)
				}
			}
			continue
		}
		name := cursor.Pending[0]
		path := filepath.Join(directory, name)
		_, kind := discoveryName(name)
		info, err := os.Lstat(path)
		if err != nil || kind == nameSocket && info.Mode().Type() != fs.ModeSocket || kind != nameSocket && !info.Mode().IsRegular() {
			cursor.Pending = cursor.Pending[1:]
			continue
		}
		if kind == nameSocket {
			// Any descriptor, including an uncertain/malformed one, prevents
			// treating its socket as an orphan. Check again before unlinking.
			if _, err := os.Lstat(strings.TrimSuffix(path, socketExtension) + descriptorExtension); !errors.Is(err, fs.ErrNotExist) {
				cursor.Pending = cursor.Pending[1:]
				continue
			}
		}
		if checked >= sweepEntries {
			result.Capped = true
			result.Next = cursor.token()
			return result, nil
		}
		checked++
		currentRoot, err := os.Lstat(directory)
		if err != nil || !os.SameFile(root, currentRoot) {
			return result, fmt.Errorf("discovery directory changed during cleanup")
		}
		removed, err := removeStaleDiscovery(ctx, path, kind, root, now)
		if removed {
			result.Removed++
		}
		if err != nil {
			result.Errors++
		}
		if ctx.Err() != nil {
			result.Capped = true
			result.Next = cursor.token()
			return result, nil
		}
		cursor.Pending = cursor.Pending[1:]
	}
}

// unchangedFile also checks metadata: rewriting an inode is not the same
// candidate. This is a local trusted-account cleanup, not an atomic filesystem
// transaction; unique native execution names are never reused by owners.
func unchangedFile(path string, previous os.FileInfo) bool {
	current, err := os.Lstat(path)
	if previous == nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	return err == nil && os.SameFile(previous, current) && previous.Mode() == current.Mode() && previous.Size() == current.Size() && previous.ModTime().Equal(current.ModTime())
}

func descriptorBytes(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, (64<<10)+1))
}

func removeStaleDiscovery(ctx context.Context, path string, kind nameKind, root os.FileInfo, now time.Time) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, nil
	}
	if kind != nameDescriptor && !expired(info.ModTime(), now) {
		return false, nil
	}
	var raw []byte
	socket := path
	if kind == nameDescriptor {
		if !info.Mode().IsRegular() {
			return false, nil
		}
		// Match the existing bounded descriptor reader before retaining bytes
		// for the final content check.
		if info.Size() > 64<<10 {
			return false, nil
		}
		raw, err = descriptorBytes(path)
		var descriptor struct {
			Socket string `json:"socket"`
		}
		if err != nil || len(raw) > 64<<10 || json.Unmarshal(raw, &descriptor) != nil {
			return false, nil
		}
		var ok bool
		socket, ok = ownedSocket(filepath.Dir(path), path, descriptor.Socket)
		if !ok || !unchangedFile(path, info) {
			return false, nil
		}
	} else if kind == nameTemporary {
		if !info.Mode().IsRegular() {
			return false, nil
		}
	} else if kind != nameSocket || info.Mode().Type() != fs.ModeSocket {
		return false, nil
	}
	var socketInfo os.FileInfo
	if kind != nameTemporary {
		socketInfo, err = os.Lstat(socket)
		if err != nil && !errors.Is(err, fs.ErrNotExist) || socketInfo != nil && socketInfo.Mode().Type() != fs.ModeSocket {
			return false, nil
		}
		conn, err := (&net.Dialer{Timeout: sweepDialTimeout}).DialContext(ctx, "unix", socket)
		if err == nil {
			_ = conn.Close()
			return false, nil
		}
		if !staleDial(err) || !unchangedFile(socket, socketInfo) {
			return false, nil
		}
	}
	currentRoot, err := os.Lstat(filepath.Dir(path))
	if err != nil || !os.SameFile(root, currentRoot) || !unchangedFile(path, info) || ctx.Err() != nil {
		return false, nil
	}
	if kind == nameDescriptor {
		current, err := descriptorBytes(path)
		if err != nil || !bytes.Equal(raw, current) || !unchangedFile(path, info) {
			return false, nil
		}
	}
	if kind != nameTemporary && !unchangedFile(socket, socketInfo) {
		return false, nil
	}
	if kind == nameSocket {
		if _, err := os.Lstat(path[:len(path)-len(socketExtension)] + descriptorExtension); !errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
	}
	if err := os.Remove(path); err != nil {
		return false, err
	}
	if kind == nameDescriptor && socketInfo != nil && unchangedFile(socket, socketInfo) {
		if err := os.Remove(socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return true, err
		}
	}
	return true, nil
}
