// Package promcfg reads, checks and describes a Prometheus configuration
// directory: prometheus.yml and the rule, target and scrape files it names.
package promcfg

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/OpsKiln/promdraft/internal/yamledit"
)

// Kind says what a file contains.
type Kind string

const (
	KindMain    Kind = "main"
	KindRules   Kind = "rules"
	KindTargets Kind = "targets"
	KindScrape  Kind = "scrape"
)

const (
	// MaxFileSize is the largest file that PromDraft reads or writes.
	MaxFileSize = 2 << 20
	maxFiles    = 1000
)

// File is one managed file.
type File struct {
	Path    string
	Kind    Kind
	Content []byte
}

// Snapshot is the complete set of managed files at one moment.
type Snapshot struct {
	Main  string
	Files map[string]File
	// Unmanaged lists patterns that point outside the config directory and
	// files that were skipped on purpose.
	Unmanaged []string

	globs []glob
}

type glob struct {
	kind    Kind
	pattern string
}

// Dir is the config directory. All access goes through os.Root, so neither
// ".." nor a symbolic link can reach a file outside it.
type Dir struct {
	Root *os.Root
	Main string
	// seen is the directory as Prometheus sees it. It differs from ours when
	// the two run in containers with different mount points.
	seen []string
}

// Open opens the directory that holds the given prometheus.yml.
func Open(configFile, prometheusDir string) (*Dir, error) {
	abs, err := filepath.Abs(configFile)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(abs))
	if err != nil {
		return nil, err
	}
	d := &Dir{Root: root, Main: filepath.Base(abs), seen: []string{filepath.ToSlash(filepath.Dir(abs))}}
	if prometheusDir != "" {
		d.seen = append(d.seen, path.Clean(filepath.ToSlash(prometheusDir)))
	}
	return d, nil
}

// File returns the full path of the main file on this computer.
func (d *Dir) File() string { return path.Join(d.seen[0], d.Main) }

// Same reports whether the path that Prometheus loads can be our main file. A
// relative path says nothing about the directory, so only the name counts.
func (d *Dir) Same(loaded string) bool {
	p := path.Clean(filepath.ToSlash(loaded))
	if path.Base(p) != d.Main {
		return false
	}
	if !path.IsAbs(p) && !filepath.IsAbs(loaded) {
		return true
	}
	for _, dir := range d.seen {
		if path.Dir(p) == strings.TrimSuffix(dir, "/") {
			return true
		}
	}
	return false
}

// Check reports whether the main file can be read and written.
func (d *Dir) Check() (readable, writable error) {
	if _, readable = d.ReadDisk(d.Main); readable != nil {
		return readable, readable
	}
	f, err := d.Root.OpenFile(d.Main, os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	return nil, f.Close()
}

// Overlay holds draft changes by path. A nil value means the file is deleted.
type Overlay map[string][]byte

// Load reads the managed files, with the overlay on top of the disk.
func (d *Dir) Load(over Overlay) (*Snapshot, error) {
	s := &Snapshot{Main: d.Main, Files: map[string]File{}}
	body, err := d.read(d.Main, over)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", d.Main, err)
	}
	s.Files[d.Main] = File{d.Main, KindMain, body}
	root, err := yamledit.Parse(body)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid YAML: %w", d.Main, err)
	}
	d.addGlobs(s, KindScrape, ".", yamledit.Get(root, "scrape_config_files"))
	d.addGlobs(s, KindRules, ".", yamledit.Get(root, "rule_files"))
	d.addTargetGlobs(s, ".", root)

	// Scrape files come first, because they can name more target files.
	for i := 0; i < len(s.globs); i++ {
		g := s.globs[i]
		names, err := d.match(g.pattern, over)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			if _, ok := s.Files[name]; ok {
				continue
			}
			if len(s.Files) >= maxFiles {
				return nil, fmt.Errorf("more than %d managed files", maxFiles)
			}
			body, err := d.read(name, over)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", name, err)
			}
			node, perr := yamledit.Parse(body)
			if perr == nil && isWebConfig(node) {
				s.note(name + " (web config with password hashes, never shown)")
				continue
			}
			s.Files[name] = File{name, g.kind, body}
			if g.kind == KindScrape && perr == nil {
				d.addTargetGlobs(s, path.Dir(name), node)
			}
		}
	}
	return s, nil
}

func isWebConfig(n *yaml.Node) bool {
	return yamledit.Get(n, "basic_auth_users") != nil || yamledit.Get(n, "tls_server_config") != nil
}

func (s *Snapshot) note(text string) {
	for _, u := range s.Unmanaged {
		if u == text {
			return
		}
	}
	s.Unmanaged = append(s.Unmanaged, text)
}

// Paths returns the file names, the main file first.
func (s *Snapshot) Paths() []string {
	out := make([]string, 0, len(s.Files))
	for p := range s.Files {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i] == s.Main) != (out[j] == s.Main) {
			return out[i] == s.Main
		}
		return out[i] < out[j]
	})
	return out
}

// Accepts reports whether the configuration names this path, and its kind. A
// file that Prometheus would not load can never be created or written.
func (s *Snapshot) Accepts(name string) (Kind, bool) {
	if !ValidPath(name) {
		return "", false
	}
	if name == s.Main {
		return KindMain, true
	}
	for _, g := range s.globs {
		if ok, _ := path.Match(g.pattern, name); ok {
			return g.kind, true
		}
	}
	return "", false
}

// Patterns returns the patterns of one kind, relative to the config directory.
func (s *Snapshot) Patterns(kind Kind) []string {
	out := []string{}
	for _, g := range s.globs {
		if g.kind == kind {
			out = append(out, g.pattern)
		}
	}
	return out
}

// ValidPath accepts only clean relative paths of YAML and JSON files.
func ValidPath(name string) bool {
	if name == "" || len(name) > 255 || strings.ContainsAny(name, "\\:\x00\r\n*?[]") || path.Clean(name) != name || !filepath.IsLocal(filepath.FromSlash(name)) {
		return false
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".yml", ".yaml", ".json":
		return true
	}
	return false
}

func (d *Dir) addGlobs(s *Snapshot, kind Kind, base string, list *yaml.Node) {
	if list == nil || list.Kind != yaml.SequenceNode {
		return
	}
	for _, n := range list.Content {
		raw := n.Value
		if raw == "" {
			continue
		}
		p := filepath.ToSlash(raw)
		if path.IsAbs(p) || filepath.IsAbs(raw) {
			inside := false
			for _, dir := range d.seen {
				if rest, ok := strings.CutPrefix(path.Clean(p), strings.TrimSuffix(dir, "/")+"/"); ok {
					p, inside = rest, true
					break
				}
			}
			if !inside {
				s.note(raw + " (outside the config directory)")
				continue
			}
		} else {
			p = path.Join(base, p)
		}
		if !filepath.IsLocal(filepath.FromSlash(p)) {
			s.note(raw + " (outside the config directory)")
			continue
		}
		s.globs = append(s.globs, glob{kind, p})
	}
}

// addTargetGlobs finds file_sd_configs at any depth.
func (d *Dir) addTargetGlobs(s *Snapshot, base string, n *yaml.Node) {
	if n == nil || n.Kind == yaml.AliasNode {
		return
	}
	if sd := yamledit.Get(n, "file_sd_configs"); sd != nil && sd.Kind == yaml.SequenceNode {
		for _, item := range sd.Content {
			d.addGlobs(s, KindTargets, base, yamledit.Get(item, "files"))
		}
	}
	for _, c := range n.Content {
		d.addTargetGlobs(s, base, c)
	}
}

func (d *Dir) match(pattern string, over Overlay) ([]string, error) {
	found, err := fs.Glob(d.Root.FS(), pattern)
	if err != nil {
		return nil, fmt.Errorf("pattern %q: %w", pattern, err)
	}
	set := map[string]bool{}
	for _, name := range found {
		if body, ok := over[name]; ok && body == nil {
			continue
		}
		if !ValidPath(name) {
			continue
		}
		if info, err := d.Root.Stat(name); err != nil || !info.Mode().IsRegular() {
			continue
		}
		set[name] = true
	}
	for name, body := range over {
		if ok, _ := path.Match(pattern, name); ok && body != nil && ValidPath(name) {
			set[name] = true
		}
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

func (d *Dir) read(name string, over Overlay) ([]byte, error) {
	if body, ok := over[name]; ok {
		if body == nil {
			return nil, fs.ErrNotExist
		}
		return body, nil
	}
	return d.ReadDisk(name)
}

// ReadDisk reads one file from the config directory.
func (d *Dir) ReadDisk(name string) ([]byte, error) {
	f, err := d.Root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(body) > MaxFileSize {
		return nil, errors.New("the file is larger than 2 MB")
	}
	return body, nil
}
