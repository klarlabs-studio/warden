// Package existinghook runs the hook a repository had before warden (#559),
// such as the one of Git LFS, next to warden's gate. The hook runs outside
// the gate: warden decides its order and whether the commit or push goes on,
// and claims nothing about what it did.
package existinghook

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// grace is how long an interrupted hook has to end by itself.
const grace = 5 * time.Second

// Hook is an existing hook as git would run it.
type Hook struct {
	Name domain.Hook
	// Path is the hook's file.
	Path string
	// Args are git's arguments to the hook.
	Args []string
	// Env is the environment git gave its hook. Warden's own variables are
	// taken out of it, and nothing is added.
	Env []string
	// Dir is the directory git ran the hook in; "" for this process's.
	Dir            string
	Stdout, Stderr io.Writer
}

// Check reports why the file at path may not run as an existing hook. It must
// be a regular file git would run, that only this user can change: what it
// says is executed at every commit or push. A symbolic link is refused,
// because the rules would be checked on one file and hold for another.
func Check(path string) error {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%s is missing", path)
	case err != nil:
		return err
	case fi.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("%s is a symbolic link; put the file it points to in its place", path)
	case !fi.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", path)
	}
	return allowed(path, fi)
}

// Failed is an existing hook that did not end well.
type Failed struct {
	Hook domain.Hook
	Path string
	How  string
}

func (e *Failed) Error() string {
	return fmt.Sprintf("the existing %s hook (%s) failed: %s", e.Hook, e.Path, e.How)
}

// Run checks the hook again and runs it with stdin, until it ends or ctx is
// cancelled. There is no time limit: an LFS upload may take long, and git
// sets none either. An interrupt ends the hook and what it started.
func (h Hook) Run(ctx context.Context, stdin string) error {
	if err := ctx.Err(); err != nil {
		return h.failed("interrupted before it started")
	}
	if err := Check(h.Path); err != nil {
		return h.failed("not run: " + err.Error())
	}
	cmd := command(h.Path, h.Args)
	cmd.Env = withoutWarden(h.Env)
	cmd.Dir = h.Dir
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout, cmd.Stderr = h.Stdout, h.Stderr
	end := group(cmd)
	if err := cmd.Start(); err != nil {
		return h.failed("not run: " + err.Error())
	}
	var ended error
	done := make(chan struct{})
	go func() {
		ended = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
		// The terminal's interrupt reaches the hook and warden together, and
		// the hook may be seen to end first.
		if ctx.Err() != nil {
			end(true, true)
			return h.failed("interrupted")
		}
		return h.ended(ended)
	case <-ctx.Done():
	}
	end(false, false)
	select {
	case <-done:
		end(true, true) // what the hook started may outlive it
	case <-time.After(grace):
		end(true, false)
		<-done
	}
	return h.failed("interrupted")
}

func (h Hook) failed(how string) error { return &Failed{Hook: h.Name, Path: h.Path, How: how} }

func (h Hook) ended(err error) error {
	var ee *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		return nil
	case errors.As(err, &ee) && ee.ExitCode() >= 0:
		return h.failed(fmt.Sprintf("exit %d", ee.ExitCode()))
	default:
		return h.failed(err.Error()) // "signal: killed"
	}
}

// withoutWarden is env without warden's own variables: they are the gate's
// business, and some name keys or permissions.
func withoutWarden(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(kv, "WARDEN_") {
			out = append(out, kv)
		}
	}
	return out
}
