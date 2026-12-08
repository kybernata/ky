package assembly

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/kybernata/ky/asset"
)

// The application registry is a documented JSON contract
// (docs/application.md, "Application registry"): consumers read the files and
// never import these types, so field names and meanings change only with
// registrySchema.
const (
	registrySchema = 1
	kyModule       = "github.com/kybernata/ky"
)

// registryCapabilities names the facilities a consumer may check for. Add a
// name only for a facility this build really supports.
var registryCapabilities = []string{"config.d", "mcp.servers", "skills.sources"}

// registryLockWait bounds how long a start can wait for a concurrent writer of
// the same entry; writers hold the lock only for a read and a rename.
const registryLockWait = 2 * time.Second

// applicationFacts are the fields every self-description shares. The registry
// entry and any other description of this application build them here, so the
// two cannot drift.
type applicationFacts struct {
	Schema       int      `json:"schema"`
	Application  string   `json:"application"`
	ConfigDir    string   `json:"config_dir"`
	ConfigD      string   `json:"config_d"`
	StateDir     string   `json:"state_dir"`
	KyVersion    string   `json:"ky_version"`
	Capabilities []string `json:"capabilities"`
}

type registryBinary struct {
	Path     string `json:"path"`
	Frontend string `json:"frontend"`
}

type registryEntry struct {
	applicationFacts
	Binaries []registryBinary `json:"binaries"`
}

// stateHome is the XDG state base shared by the default history stores and
// the registry folder.
func stateHome() (string, error) {
	if root := os.Getenv("XDG_STATE_HOME"); root != "" {
		return root, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state"), nil
}

func describeApplication(name string, resolver *asset.Resolver, stateBase string) applicationFacts {
	return applicationFacts{
		Schema:       registrySchema,
		Application:  name,
		ConfigDir:    resolver.UserDir(),
		ConfigD:      filepath.Join(resolver.UserDir(), "config.d"),
		StateDir:     filepath.Join(stateBase, name),
		KyVersion:    kyVersion(),
		Capabilities: slices.Clone(registryCapabilities),
	}
}

// kyVersion is the Ky module version this binary was built from: the main
// module for Ky itself, the dependency for a variant. A local folder
// replacement has no version, so it reads as an unversioned build.
func kyVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	if info.Main.Path == kyModule {
		return info.Main.Version
	}
	for _, dep := range info.Deps {
		if dep.Path != kyModule {
			continue
		}
		if dep.Replace != nil {
			if dep.Replace.Version == "" {
				return "(devel)"
			}
			return dep.Replace.Version
		}
		return dep.Version
	}
	return ""
}

// invokedExecutable preserves the invoked name (including kyl/xyl and custom
// symlinks), not the application asset namespace or a symlink-resolved binary
// identity. It is empty when the path cannot be found. Tests replace it.
var invokedExecutable = func() string {
	executable, err := exec.LookPath(os.Args[0])
	if err != nil {
		return ""
	}
	path, err := filepath.Abs(executable)
	if err != nil {
		return ""
	}
	return path
}

// recordApplication merges self into the entry for facts.Application under
// folder. It rewrites the entry only when its content changes, and it leaves
// an entry from a newer schema alone. Concurrent writers of one entry
// serialize on its lock; each writer replaces the entry with a rename, so a
// reader sees the old or the new entry and never a partial one.
func recordApplication(folder string, facts applicationFacts, self registryBinary) error {
	if !filepath.IsAbs(folder) {
		return fmt.Errorf("registry folder %q is not absolute", folder)
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(folder); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("registry folder %s is not a directory", folder)
	}
	name := facts.Application
	unlock, err := lockRegistry(filepath.Join(folder, name+".lock"))
	if err != nil {
		return err
	}
	defer unlock()

	path := filepath.Join(folder, name+".json")
	previous, err := readRegistryEntry(path)
	if err != nil {
		return err
	}
	var old registryEntry
	if previous != nil && json.Unmarshal(previous, &old) == nil && old.Schema > registrySchema {
		return nil
	}
	entry := registryEntry{applicationFacts: facts, Binaries: mergeBinaries(old.Binaries, self)}
	content, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}
	content = append(content, '\n')
	if bytes.Equal(content, previous) {
		return nil
	}
	return replaceFile(folder, "."+name+".json.tmp-*", path, content)
}

func lockRegistry(path string) (func(), error) {
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(registryLockWait)
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
				_ = lock.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			_ = lock.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// readRegistryEntry returns nil for a missing entry. Anything but a regular
// file is refused rather than followed or replaced.
func readRegistryEntry(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("registry entry %s is not a regular file", path)
	}
	return os.ReadFile(path)
}

// mergeBinaries keeps previously listed binaries that still exist, replaces
// the entry for self's path, and sorts by path so the content is stable. A
// binary whose existence cannot be checked is kept: only a path that is
// certainly gone is dropped.
func mergeBinaries(previous []registryBinary, self registryBinary) []registryBinary {
	byPath := map[string]registryBinary{}
	for _, b := range previous {
		if !filepath.IsAbs(b.Path) || b.Frontend == "" {
			continue
		}
		if _, err := os.Stat(b.Path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		byPath[b.Path] = b
	}
	if self.Path != "" {
		byPath[self.Path] = self
	}
	merged := make([]registryBinary, 0, len(byPath))
	for _, b := range byPath {
		merged = append(merged, b)
	}
	slices.SortFunc(merged, func(a, b registryBinary) int { return strings.Compare(a.Path, b.Path) })
	return merged
}

func replaceFile(folder, pattern, path string, content []byte) error {
	f, err := os.CreateTemp(folder, pattern)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
