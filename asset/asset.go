// Package asset resolves read-only application assets with per-file overrides.
package asset

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Layer names an embedded/default filesystem. Earlier layers take precedence.
type Layer struct {
	Name string
	FS   fs.FS
}

// Options separates application identity from the process or binary name.
type Options struct {
	Name string
	// ConfigHome defaults to os.UserConfigDir (XDG_CONFIG_HOME on Linux).
	ConfigHome string
	// ShareDir optionally selects an installed asset root, e.g. /usr/share/xy/assets.
	// It is read below user overrides and above embedded layers. Empty disables it.
	ShareDir string
	Embedded []Layer
}

// ReservedName is the one valid path component that cannot be a namespace:
// it names the shared application registry folder beside the namespaces'
// default history stores (docs/application.md, "Application registry").
const ReservedName = "ky-applications"

// Asset includes the selected bytes and their origin. Path is a disk path for
// disk sources and a slash-relative asset name for embedded sources. A failed
// selected-file read retains Source/Path; a missing optional asset has neither.
type Asset struct {
	Bytes  []byte
	Source string
	Path   string
}

// Resolver reads user overrides, optional installed assets and embedded layers.
// It creates no directories and never searches another application namespace.
type Resolver struct {
	user     string
	share    string
	embedded []Layer
}

// New constructs a resolver. A namespace is one path component; embedded layer
// names must be nonempty and unique so provenance identifies the selected layer.
func New(options Options) (*Resolver, error) {
	if !fs.ValidPath(options.Name) || options.Name == "." || strings.ContainsAny(options.Name, `/\`) {
		return nil, errors.New("asset namespace must be one path component")
	}
	if options.Name == ReservedName {
		return nil, fmt.Errorf("asset namespace %q is reserved for the application registry", ReservedName)
	}
	home := options.ConfigHome
	if home == "" {
		var err error
		home, err = os.UserConfigDir()
		if err != nil {
			return nil, err
		}
	}
	if !filepath.IsAbs(home) || (options.ShareDir != "" && !filepath.IsAbs(options.ShareDir)) {
		return nil, errors.New("asset configuration and share directories must be absolute")
	}
	seen := map[string]bool{}
	for _, layer := range options.Embedded {
		if layer.Name == "" || seen[layer.Name] || layer.FS == nil {
			return nil, errors.New("embedded layers require unique names and non-nil filesystems")
		}
		seen[layer.Name] = true
	}
	return &Resolver{user: filepath.Join(home, options.Name), share: options.ShareDir, embedded: append([]Layer(nil), options.Embedded...)}, nil
}

// UserDir returns the absolute user configuration folder of this namespace.
// The folder may not exist.
func (r *Resolver) UserDir() string { return r.user }

func validName(name string) error {
	if !fs.ValidPath(name) || name == "." || strings.Contains(name, `\`) {
		return &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	return nil
}

// Read resolves one file: user override, installed share, then embedded layers.
// Only missing files fall through. Other errors identify the selected origin.
func (r *Resolver) Read(name string) (Asset, error) {
	a, found, err := r.ReadOverride(name)
	if found || err != nil {
		return a, err
	}
	return r.ReadDefault(name)
}

// ReadOverride reads only the application's user configuration tree.
func (r *Resolver) ReadOverride(name string) (Asset, bool, error) {
	if err := validName(name); err != nil {
		return Asset{}, false, err
	}
	return readDisk(r.user, name, "user")
}

// ReadOverrides reads direct *.yaml children of a user directory in lexical
// order. Only an absent directory is ignored; selected unreadable files fail.
// Installed/embedded directories and other application namespaces are not read.
func (r *Resolver) ReadOverrides(directory string) ([]Asset, error) {
	if err := validName(directory); err != nil {
		return nil, err
	}
	path := filepath.Join(r.user, directory)
	entries, err := os.ReadDir(path)
	if errors.Is(err, fs.ErrNotExist) {
		if _, statErr := os.Lstat(path); errors.Is(statErr, fs.ErrNotExist) {
			return nil, nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("asset user %s: %w", path, err)
	}
	var result []Asset
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		a, found, err := r.ReadOverride(directory + "/" + entry.Name())
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, &fs.PathError{Op: "read", Path: filepath.Join(path, entry.Name()), Err: fs.ErrNotExist}
		}
		result = append(result, a)
	}
	return result, nil
}

// ReadDefault bypasses user overrides, reading installed then embedded defaults.
func (r *Resolver) ReadDefault(name string) (Asset, error) {
	if err := validName(name); err != nil {
		return Asset{}, err
	}
	if r.share != "" {
		a, found, err := readDisk(r.share, name, "share")
		if found || err != nil {
			return a, err
		}
	}
	for _, layer := range r.embedded {
		a, err := read(layer.FS, name, "embedded:"+layer.Name, name)
		if !errors.Is(err, fs.ErrNotExist) {
			return a, err
		}
	}
	return Asset{}, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
}

func readDisk(root, name, source string) (Asset, bool, error) {
	path := filepath.Join(root, filepath.FromSlash(name))
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Asset{}, false, nil
		}
		return Asset{}, false, fmt.Errorf("asset %s %s: %w", source, path, err)
	}
	// An existing but dangling symlink (or a file removed during this read) is
	// a broken selection, not permission to silently use different instructions.
	a, err := read(os.DirFS(root), name, source, path)
	return a, true, err
}

func read(tree fs.FS, name, source, path string) (Asset, error) {
	data, err := fs.ReadFile(tree, name)
	if err != nil {
		return Asset{Source: source, Path: path}, fmt.Errorf("asset %s %s: %w", source, path, err)
	}
	return Asset{Bytes: data, Source: source, Path: path}, nil
}
