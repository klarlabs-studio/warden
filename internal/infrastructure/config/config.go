// Package config is the infrastructure adapter that persists and loads Warden's
// .warden.yaml. It is the anti-corruption boundary between the on-disk YAML
// representation and the domain Config value object: parsing/serialization
// concerns live here, never in the domain or the policy resolution service.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"go.klarlabs.de/warden/internal/domain"
)

// FileName is the repo-root config file Warden reads. Workspace selection
// forces a full run when it changes, so both read the one domain constant.
const FileName = domain.WardenConfigFile

// maxConfigBytes caps a single config file (the root .warden.yaml or any
// extends target). A real Warden policy is a few KiB; the cap defends the
// loader against an accidentally or maliciously huge file exhausting memory.
const maxConfigBytes = 1 << 20 // 1 MiB

// Repository loads and saves the domain Config for a single repository root. It
// satisfies the application's ConfigRepository port.
type Repository struct {
	root string
}

// NewRepository binds a config Repository to a repository root directory.
func NewRepository(root string) *Repository { return &Repository{root: root} }

// Load reads and parses .warden.yaml, resolving any `extends:` chain. A missing
// file is not an error: it yields a zero Config so callers fall back to
// documented defaults.
func (r *Repository) Load() (domain.Config, error) {
	cfg, layers, err := loadFrom(r.root, filepath.Join(r.root, FileName), nil)
	if err != nil {
		return domain.Config{}, err
	}
	return finish(cfg, layers)
}

// Exists reports whether the repo has a .warden.yaml at all.
//
// Callers must not infer this from a loaded Config: a missing file and a file
// that happens to set only fields the caller does not inspect both parse to the
// same values, and treating the second as absent overwrites a real policy. That
// is exactly how `warden init` used to reset a config that configured `steps:`
// and `trusted_keys:` but no `commands:`.
//
// It asks whether anything is at that path, without following a symlink
// (#473 review): a dangling .warden.yaml symlink is a file someone put
// there, not an absent config, and following it is how init came to write
// its starter config at the link's target, outside the repository.
func (r *Repository) Exists() bool {
	_, err := os.Lstat(filepath.Join(r.root, FileName))
	return err == nil
}

// CheckReadable reports whether the existing .warden.yaml can be read and
// parsed as YAML: a caller keeping a config it never loads (init, #445) must
// still refuse one nobody can load, such as a file it may not read, a
// directory, or a symlink to nothing, rather than report it "unchanged".
func (r *Repository) CheckReadable() error {
	path := filepath.Join(r.root, FileName)
	data, err := readConfigFile(path)
	if err != nil {
		return fmt.Errorf("%s exists but cannot be read: %w", path, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("%s exists but is not valid YAML: %w", path, err)
	}
	return nil
}

// HooksDeprecation is the notice for a .warden.yaml that sets hooks: (#474).
const HooksDeprecation = "`hooks:` in .warden.yaml is deprecated and has no effect: hooks are installed per clone with `warden init --hooks` and `warden hooks enable|disable`. Remove the key; a later minor release will stop accepting it (#474)."

// PrePushPrefixIgnored is the notice for a .warden.yaml that sets
// pre_push_prefix: (#542).
const PrePushPrefixIgnored = "`pre_push_prefix:` in .warden.yaml is ignored: a repository cannot choose what wraps its own gate. It is a user setting, in config.yaml in warden's user config directory (#542)."

// PrePushPrefixCancelExitsIgnored is the notice for a .warden.yaml that sets
// pre_push_prefix_cancel_exits: (#546).
const PrePushPrefixCancelExitsIgnored = "`pre_push_prefix_cancel_exits:` in .warden.yaml is ignored: which exits of the gate prefix mean cancelled is a user setting, in config.yaml in warden's user config directory (#546)."

// Deprecations names the keys the repository's own .warden.yaml sets that
// have no effect (a deprecated one, or one only the user may set), as notices
// to show the user. The key counts whatever its value: an
// empty or all-false hooks: is as inert as any other. A file that cannot be
// read or parsed reports nothing here; loading it reports why.
func (r *Repository) Deprecations() []string {
	data, err := readConfigFile(filepath.Join(r.root, FileName))
	if err != nil {
		return nil
	}
	var doc yaml.Node
	if yaml.Unmarshal(data, &doc) != nil || len(doc.Content) == 0 {
		return nil
	}
	var notes []string
	if mapValue(doc.Content[0], "hooks") != nil {
		notes = append(notes, HooksDeprecation)
	}
	if mapValue(doc.Content[0], "pre_push_prefix") != nil {
		notes = append(notes, PrePushPrefixIgnored)
	}
	if mapValue(doc.Content[0], "pre_push_prefix_cancel_exits") != nil {
		notes = append(notes, PrePushPrefixCancelExitsIgnored)
	}
	return notes
}

// maxExtends bounds the extends chain so a misconfiguration can't loop forever.
const maxExtends = 10

// loadFrom parses the config at path and, if it extends a base, loads that base
// and overlays this config on top. root is the repository root every config in
// the chain must stay within; seen carries the chain so far to detect cycles
// and cap depth. It also returns each file's own parsed config, child first, so
// a profile floor violation can name the file that set the offending value.
func loadFrom(root, path string, seen []string) (domain.Config, []layer, error) {
	data, err := readConfigFile(path)
	if os.IsNotExist(err) {
		return domain.Config{}, nil, nil
	}
	if err != nil {
		return domain.Config{}, nil, err
	}
	cfg, err := Parse(data)
	if err != nil {
		return domain.Config{}, nil, err
	}
	if err := cfg.Validate(); err != nil {
		return domain.Config{}, nil, fmt.Errorf("%s: %w", path, err)
	}
	self := layer{name: displayName(root, path), cfg: cfg}
	if cfg.Extends == "" {
		return cfg, []layer{self}, nil
	}

	if len(seen) >= maxExtends {
		return domain.Config{}, nil, fmt.Errorf("extends chain too deep (>%d) at %s", maxExtends, path)
	}
	basePath := cfg.Extends
	if !filepath.IsAbs(basePath) {
		basePath = filepath.Join(filepath.Dir(path), basePath)
	}
	basePath = filepath.Clean(basePath)
	// Containment: an extends target — relative or absolute — must resolve
	// inside the repo root. Otherwise a repo .warden.yaml could inherit
	// commands: (which later run via `sh -c`) from an un-versioned file such as
	// `extends: /etc/x.yaml` or `../../shared.yaml`, or read an arbitrary file.
	// Inherited policy must be committed to the repo, not pulled from outside.
	if !within(root, basePath) {
		return domain.Config{}, nil, fmt.Errorf("extends target %s escapes repo root %s", basePath, root)
	}
	chain := make([]string, 0, len(seen)+1)
	chain = append(chain, seen...)
	chain = append(chain, filepath.Clean(path))
	if slices.Contains(chain, basePath) {
		return domain.Config{}, nil, fmt.Errorf("extends cycle: %s already in the chain", basePath)
	}
	base, baseLayers, err := loadFrom(root, basePath, chain)
	if err != nil {
		return domain.Config{}, nil, fmt.Errorf("load extends base %s: %w", basePath, err)
	}
	if err := checkProfileRatchet(self, base, baseLayers); err != nil {
		return domain.Config{}, nil, err
	}
	return cfg.OverlayOnto(base), append([]layer{self}, baseLayers...), nil
}

// FileReaderAtRef reads a repo-relative path as committed at some fixed git ref,
// returning found=false when the ref has no such file. It is the seam that lets
// ResolveAtRef walk the same extends chain Load walks, but against committed
// bytes at a ref rather than the working tree.
type FileReaderAtRef func(repoRelPath string) (data []byte, found bool, err error)

// ResolveAtRef resolves the config — including its extends chain — as committed
// at a git ref, using read to fetch each file. It mirrors Load's semantics
// (extends overlay, cycle and depth caps, repo-root containment, the byte cap)
// but in ref-relative POSIX path space, so a range gate can read its
// trusted-signer roster from the trusted base rather than the head it is
// checking. A ref with no root config yields a zero Config.
func ResolveAtRef(read FileReaderAtRef) (domain.Config, error) {
	cfg, layers, err := resolveAtRef(read, FileName, nil)
	if err != nil {
		return domain.Config{}, err
	}
	return finish(cfg, layers)
}

// finish checks the merged chain for what no single file can be checked for,
// then puts its profile into force.
func finish(cfg domain.Config, layers []layer) (domain.Config, error) {
	if err := cfg.ValidateEffective(); err != nil {
		name := FileName
		if len(layers) > 1 {
			name += " (with its extends chain)"
		}
		return domain.Config{}, fmt.Errorf("%s: %w", name, err)
	}
	return applyProfile(cfg, layers)
}

func resolveAtRef(read FileReaderAtRef, relPath string, seen []string) (domain.Config, []layer, error) {
	data, found, err := read(relPath)
	if err != nil {
		return domain.Config{}, nil, err
	}
	if !found {
		return domain.Config{}, nil, nil
	}
	if len(data) > maxConfigBytes {
		return domain.Config{}, nil, fmt.Errorf("read %s at ref: config exceeds %d bytes", relPath, maxConfigBytes)
	}
	cfg, err := Parse(data)
	if err != nil {
		return domain.Config{}, nil, err
	}
	if err := cfg.Validate(); err != nil {
		return domain.Config{}, nil, fmt.Errorf("%s: %w", relPath, err)
	}
	self := layer{name: relPath, cfg: cfg}
	if cfg.Extends == "" {
		return cfg, []layer{self}, nil
	}
	if len(seen) >= maxExtends {
		return domain.Config{}, nil, fmt.Errorf("extends chain too deep (>%d) at %s", maxExtends, relPath)
	}
	basePath, ok := resolveRelExtends(relPath, cfg.Extends)
	if !ok {
		return domain.Config{}, nil, fmt.Errorf("extends target %q escapes repo root", cfg.Extends)
	}
	chain := make([]string, 0, len(seen)+1)
	chain = append(chain, seen...)
	chain = append(chain, pathpkg.Clean(relPath))
	if slices.Contains(chain, basePath) {
		return domain.Config{}, nil, fmt.Errorf("extends cycle: %s already in the chain", basePath)
	}
	base, baseLayers, err := resolveAtRef(read, basePath, chain)
	if err != nil {
		return domain.Config{}, nil, fmt.Errorf("load extends base %s: %w", basePath, err)
	}
	if err := checkProfileRatchet(self, base, baseLayers); err != nil {
		return domain.Config{}, nil, err
	}
	return cfg.OverlayOnto(base), append([]layer{self}, baseLayers...), nil
}

// resolveRelExtends joins a repo-relative extends target against the directory
// of the file that declared it, staying in POSIX repo-relative space. It rejects
// an absolute target or one that escapes the repo root (a leading ".." after
// cleaning) — inherited policy must be committed inside the repo, matching Load's
// containment rule but expressed in ref-path space.
func resolveRelExtends(fromRel, extends string) (string, bool) {
	if pathpkg.IsAbs(extends) {
		return "", false
	}
	joined := pathpkg.Clean(pathpkg.Join(pathpkg.Dir(fromRel), extends))
	if joined == ".." || strings.HasPrefix(joined, "../") {
		return "", false
	}
	return joined, true
}

// within reports whether target is contained within root (root itself or a
// descendant). Both are resolved to absolute, cleaned form first so a lexical
// ".." escape or an absolute path outside the repo is rejected.
func within(root, target string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// readConfigFile reads a config file, capping the read at maxConfigBytes so an
// oversized file can't exhaust memory. A missing file surfaces os.ErrNotExist
// unchanged so the caller can treat it as "no config".
func readConfigFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(data) > maxConfigBytes {
		return nil, fmt.Errorf("read %s: config exceeds %d bytes", path, maxConfigBytes)
	}
	return data, nil
}

// rename is os.Rename; a test replaces it to make the final step fail.
var rename = os.Rename

// Save serializes cfg to .warden.yaml, writing only the settings cfg actually
// makes.
//
// Encoding the struct as it stands writes every field it has — some sixty
// lines of `extends: ""`, `limits: null` and `trusted_keys: []` around the
// dozen that say something. That is what `warden init` used to hand a new
// user as their policy file: the settings they had to read were the ones
// hardest to find, and each empty key looked like a decision somebody had
// made. Config layers already treat a zero value as "not set" (see
// domain.Config merging), so the empty keys carried no information either.
//
// Save writes a new config or replaces an existing regular file, and
// nothing else (#473 review). It refuses a symlink, dangling or not, and
// any other non-regular file it finds with Lstat, so it never writes
// through a link to a file outside the repository. A replacement is
// atomic: the bytes go to a temporary file in the same directory, renamed
// over the path, and rename replaces the path itself, not what a link at it
// would name. Whether an existing config may be replaced at all is the
// caller's call: `warden init` never does (writeStarterConfig, #445);
// `warden import --write` does.
func (r *Repository) Save(cfg domain.Config) (err error) {
	path := filepath.Join(r.root, FileName)
	data, err := marshalSet(cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	// A new config is 0644; a replaced one keeps its own permission bits,
	// so a config its owner restricted to 0600 is not widened (#473 review).
	perm := os.FileMode(0o644)
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file (%s): warden does not write through it", path, info.Mode().Type())
	} else if err == nil {
		perm = info.Mode().Perm()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("write %s: %w", path, err)
	}
	tmp, err := os.CreateTemp(r.root, FileName+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// marshalSet encodes cfg without the keys whose value is the one an empty
// Config already has. The comparison is against the encoding of
// domain.Config{} itself rather than a list of "empty-looking" values, so
// there is no second definition of zero to keep in step with the struct.
func marshalSet(cfg domain.Config) ([]byte, error) {
	var doc, zero yaml.Node
	if err := doc.Encode(cfg); err != nil {
		return nil, err
	}
	if err := zero.Encode(domain.Config{}); err != nil {
		return nil, err
	}
	pruneUnset(&doc, &zero)
	return yaml.Marshal(&doc)
}

// pruneUnset removes from the mapping n every key whose value equals the same
// key's value in zero. A key zero does not have is one the caller named — a
// step under commands:, a hook under steps: — and is kept whatever it holds,
// so an intentionally empty placeholder survives. Keys named in whole are kept
// as encoded, at this level only.
func pruneUnset(n, zero *yaml.Node, whole ...string) {
	if n.Kind != yaml.MappingNode || zero.Kind != yaml.MappingNode {
		return
	}
	kept := n.Content[:0]
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, val := n.Content[i], n.Content[i+1]
		if slices.Contains(whole, key.Value) {
			kept = append(kept, key, val)
			continue
		}
		if zv := mapValue(zero, key.Value); zv != nil {
			if sameNode(val, zv) {
				continue
			}
			pruneUnset(val, zv)
		}
		kept = append(kept, key, val)
	}
	n.Content = kept
}

// sameNode reports whether two nodes encode the same value.
func sameNode(a, b *yaml.Node) bool {
	if a.Kind != b.Kind || a.Tag != b.Tag || a.Value != b.Value || len(a.Content) != len(b.Content) {
		return false
	}
	for i := range a.Content {
		if !sameNode(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}

// mapValue returns the value node for key in a mapping node, or nil.
func mapValue(mapping *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

// Parse decodes config bytes, rejecting unknown fields so typos surface early.
// Exported for callers (and tests) that hold raw bytes rather than a file.
func Parse(data []byte) (domain.Config, error) {
	var cfg domain.Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		if unknownField(err) {
			return domain.Config{}, fmt.Errorf("parse config: %w\n%s", err, newerReleaseHint())
		}
		return domain.Config{}, fmt.Errorf("parse config: %w", err)
	}
	return cfg, nil
}

// ReaderVersion is the running warden's version, for the unknown-key hint. The
// CLI sets it at start-up; empty reads as "this warden".
var ReaderVersion string

// unknownField reports whether a decode failed on a key the Config type does
// not have.
func unknownField(err error) bool {
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return false
	}
	for _, e := range te.Errors {
		if strings.Contains(e, "not found in type") {
			return true
		}
	}
	return false
}

// newerReleaseHint explains the most common cause of an unknown key once the
// typo is ruled out: the config was written for a newer warden. Every new key
// breaks older readers hard, so saying so turns a baffling parse error into an
// upgrade instruction.
func newerReleaseHint() string {
	v := strings.TrimPrefix(strings.TrimSpace(ReaderVersion), "v")
	if v == "" {
		return "hint: if the key is spelled correctly, it may need a newer warden than this one"
	}
	return "hint: if the key is spelled correctly, it may need a newer warden than v" + v
}
