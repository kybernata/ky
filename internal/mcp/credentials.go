package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kybernata/ky/config"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

var errAuthRequired = errors.New("OAuth authorization required; run mcp login for this server, then reopen/restart (call not retried)")

var errInvalidCredential = errors.New("invalid credential record; run mcp logout for this server to clear local state, then mcp login; provider grant may remain")

const credentialRecordLimit = 1 << 20

// One record belongs to an exact connection in an application/server namespace.
// Generation is retained as a tombstone on logout, not deleted: old owners must
// not resurrect a removed grant, including after another process logs in again.
type credential struct {
	Version           int
	Binding           string
	Generation        string
	Resource          string
	MetadataURL       string
	IssuerMetadataURL string
	ResourceMeta      *oauthex.ProtectedResourceMetadata
	IssuerMeta        *oauthex.AuthServerMeta
	Registration      *oauthex.ClientRegistrationResponse
	Token             *oauth2.Token
	Scopes            []string
	ScopeKnown        bool
	RefreshPending    bool
}

type credentialStore struct {
	directory string
	key       string
}

func storeFor(namespace, server string, connection *config.Connection) (*credentialStore, error) {
	if namespace == "" {
		namespace = "ky"
	}
	if namespace == "." || strings.ContainsAny(namespace, `/\\`) {
		return nil, errors.New("invalid credential namespace")
	}
	root := os.Getenv("XDG_DATA_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, errors.New("credential home unavailable")
		}
		root = filepath.Join(home, ".local", "share")
	}
	if !filepath.IsAbs(root) {
		return nil, errors.New("credential data home must be absolute")
	}
	binding, _ := json.Marshal(struct {
		Namespace, Server string
		Connection        *config.Connection
	}{namespace, server, connection})
	hash := sha256.Sum256(binding)
	return &credentialStore{directory: filepath.Join(root, namespace, "mcp-auth"), key: fmt.Sprintf("%x", hash)}, nil
}

// Offline reads never create a store or lock. Atomic rename makes them complete
// old/new snapshots. Credential contents and filesystem errors are never printed.
func (s *credentialStore) read() (*credential, error) {
	if err := privateDirectory(s.directory, false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errors.New("unsafe or unavailable credential directory")
	}
	f, err := privateFile(filepath.Join(s.directory, s.key+".json"), false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("unsafe or unavailable credential file")
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, credentialRecordLimit+1))
	if err != nil {
		return nil, errors.New("credential read unavailable")
	}
	var c credential
	if len(data) > credentialRecordLimit || json.Unmarshal(data, &c) != nil || c.Version != 1 || c.Binding != s.key || c.Generation == "" {
		return nil, errInvalidCredential
	}
	return &c, nil
}

func (s *credentialStore) write(c *credential) error {
	c.Version, c.Binding = 1, s.key
	// Bound the complete serialized record, not individual discovery documents.
	// A successful replacement must always be readable by the next owner.
	data, err := json.Marshal(c)
	if err != nil {
		return errors.New("credential serialization failed")
	}
	data = append(data, '\n')
	if len(data) > credentialRecordLimit {
		return errors.New("credential record exceeds supported storage size; previous credentials preserved")
	}
	// Refuse replacing even an in-root symlink or a permissive existing file.
	if f, err := privateFile(filepath.Join(s.directory, s.key+".json"), false); err == nil {
		_ = f.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("unsafe credential destination")
	}
	f, err := os.CreateTemp(s.directory, ".credential-*")
	if err != nil {
		return errors.New("credential storage unavailable")
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(s.directory, s.key+".json"))
	}
	if err == nil {
		d, openErr := os.Open(s.directory)
		if openErr == nil {
			err = errors.Join(d.Sync(), d.Close())
		} else {
			err = openErr
		}
	}
	if err != nil {
		return errors.New("credential persistence failed; durable success not established")
	}
	return nil
}

func (s *credentialStore) locked(ctx context.Context, fn func() error) error {
	if privateDirectory(s.directory, true) != nil {
		return errors.New("unsafe or unavailable credential directory")
	}
	f, err := privateFile(filepath.Join(s.directory, s.key+".lock"), true)
	if err != nil {
		return errors.New("unsafe or unavailable credential lock")
	}
	defer func() { _ = f.Close() }()
	for {
		acquired, err := credentialLock(f)
		if err != nil {
			return errors.New("credential locking unavailable")
		}
		if acquired {
			defer credentialUnlock(f)
			return fn()
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func newCredential() *credential { return &credential{Generation: rand.Text()} }
