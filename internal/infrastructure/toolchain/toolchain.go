// Package toolchain observes the executables and platform a tree-scoped
// proof fingerprints (ADR 0010). It reports what it finds on this machine and
// asserts nothing about what those executables start in turn.
package toolchain

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"go.klarlabs.de/warden/internal/domain"
)

// Prober implements application.Toolchain against this process's PATH, which
// is the PATH a step's `sh -c` inherits.
type Prober struct{}

// Probe resolves each name on PATH, follows symlinks to the file itself, and
// digests it. A name that does not resolve, or a file that cannot be read,
// probes with an empty path and digest: "not found" is an observation too, and
// it differs from any found binary.
func (Prober) Probe(names []string) []domain.ToolProbe {
	out := make([]domain.ToolProbe, 0, len(names))
	for _, name := range names {
		probe := domain.ToolProbe{Name: name}
		if path, err := exec.LookPath(name); err == nil {
			if resolved, err := filepath.EvalSymlinks(path); err == nil {
				if digest, err := fileDigest(resolved); err == nil {
					probe.Path, probe.Digest = resolved, digest
				}
			}
		}
		out = append(out, probe)
	}
	return out
}

// Platform is GOOS/GOARCH of this warden.
func (Prober) Platform() string { return runtime.GOOS + "/" + runtime.GOARCH }

func fileDigest(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // a PATH entry the probe resolved; read only
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
}
