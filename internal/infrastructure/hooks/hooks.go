// Package hooks installs and manages the native git hook shims that trigger
// Warden (§4.1). Each shim is a tiny script that execs the warden binary for
// the matching hook; the real work stays in the daemon, never the shim.
package hooks

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/existinghook"
)

// managedMarker identifies a hook file Warden owns, so enable/disable can
// safely overwrite or remove it without clobbering a hand-written hook.
const managedMarker = "# warden-managed-hook"

// releaseRepo is the GitHub repo the self-bootstrapping shim downloads pinned
// binaries from.
const releaseRepo = "klarlabs-studio/warden"

// shim is the hook script body. It is self-bootstrapping and version-pinned:
// prefer a `warden` on PATH; else use (or fetch, once) a pinned static binary
// cached under ~/.warden/bin/<version>. So a repo adopted with `npx
// @klarlabs-studio/warden init` keeps working on every later commit/push with no
// global install. The script forwards git's stdin and exits with warden's
// status, so a failing gate blocks git. A version that is not a real release
// (empty/dev/snapshot) skips the download branch and requires a warden on PATH.
//
// Scope of the pin: PATH wins unconditionally, so the pin governs the
// no-global-install cohort — it is a bootstrap floor, NOT a team-wide version
// lock. Forcing it would break the ordinary "I installed warden" workflow, so
// instead the shim makes the skew *visible*: when a PATH binary's version
// differs from the pin it prints one line naming both and which one is running,
// at the moment it matters rather than after the fact in `warden why`.
//
// Supply-chain integrity: the self-fetched tarball is verified against the
// SHA-256 published in the release's checksums.txt *before* it is ever made
// executable — a mismatch (or an absent tool/checksum) fails closed (exit 1).
// The cached binary is re-verified on every run against the digest recorded at
// install time, so post-install tampering or bitrot is caught and re-fetched.
// The cache lives in a user-only (0700) directory. Residual gap: checksums.txt
// is fetched over the same TLS/host as the tarball and is not yet signature-
// verified here, so this defends against corruption, CDN/asset tampering and
// accidental drift, but not a determined TLS-breaking MITM — signature
// verification of a cosign-signed checksums.txt is the follow-up that closes it.
//
// Every variable it sets begins with _wd_: setting one the user exported would
// change it for the gate and for a kept hook (#559).
func shim(hook domain.Hook, version string, existing bool) string {
	return fmt.Sprintf(`#!/bin/sh
%s
# pinned: %s
_wd_hook=%s
_wd_ver=%q

# --- integrity helpers -------------------------------------------------------
# Print the SHA-256 of $1 as a bare hex digest (empty if no tool is available).
_wd_sha256() {
  if   command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'
  elif command -v shasum    >/dev/null 2>&1; then shasum -a 256 "$1" | awk '{print $1}'
  else echo ""; fi
}
_wd_have_sha() { command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1; }
_wd_fetch() { # $1 url  $2 dest-file
  if   command -v curl >/dev/null 2>&1; then curl -fsSL "$1" -o "$2"
  elif command -v wget >/dev/null 2>&1; then wget -qO "$2" "$1"
  else echo "warden: need curl or wget to fetch $1" >&2; return 1; fi
}

# Resolve the warden binary: prefer one on PATH, else the pinned cached binary
# (fetched once, checksum-verified), so a repo adopted with no global install
# keeps working. PATH wins on purpose — the pin is a bootstrap floor, not a
# team-wide lock — and any resulting version skew is reported by the preflight
# below rather than silently tolerated.
_wd_from_path=0
if command -v warden >/dev/null 2>&1; then
  _wd_bin=warden
  _wd_from_path=1
else
  case "$_wd_ver" in ""|*dev*|*snapshot*)
    echo "warden: not installed and no pinned release ($_wd_ver); install: npx @klarlabs-studio/warden, or https://github.com/%s" >&2
    exit 1 ;;
  esac
  _wd_os=$(uname -s | tr '[:upper:]' '[:lower:]')
  _wd_exe=warden
  _wd_ext=tar.gz
  # Git's sh on Windows names itself mingw64_nt-10.0-…; the release has a zip.
  case "$_wd_os" in mingw*|msys*|cygwin*) _wd_os=windows; _wd_exe=warden.exe; _wd_ext=zip ;; esac
  _wd_bindir="$HOME/.warden/bin/$_wd_ver"
  _wd_bin="$_wd_bindir/$_wd_exe"
  _wd_sha_file="$_wd_bindir/warden.sha256"

  # Re-verify the cached binary on *every* run against the digest recorded at
  # verified-install time. A mismatch (tamper, bitrot, partial write) discards
  # the cache and forces a fresh, checksum-verified download — we never exec an
  # unverified binary.
  if [ -x "$_wd_bin" ]; then
    _wd_want=$(cat "$_wd_sha_file" 2>/dev/null || echo "")
    _wd_got=$(_wd_sha256 "$_wd_bin")
    if [ -z "$_wd_want" ] || [ -z "$_wd_got" ] || [ "$_wd_want" != "$_wd_got" ]; then
      echo "warden: cached binary failed its integrity check — refetching" >&2
      rm -f "$_wd_bin" "$_wd_sha_file"
    fi
  fi

  if [ ! -x "$_wd_bin" ]; then
    if ! _wd_have_sha; then
      echo "warden: cannot verify the download (need sha256sum or shasum); put warden on PATH instead" >&2
      exit 1
    fi
    _wd_arch=$(uname -m)
    case "$_wd_arch" in x86_64|amd64) _wd_arch=amd64 ;; aarch64|arm64) _wd_arch=arm64 ;; esac
    # The tag has a leading v, the archive's name has none, and a pin may be
    # written either way (#573).
    _wd_num=${_wd_ver#v}
    _wd_archive="warden_${_wd_num}_${_wd_os}_${_wd_arch}.${_wd_ext}"
    _wd_base="https://github.com/%s/releases/download/v$_wd_num"

    # Private, user-only cache dir (0700): keep other local accounts from
    # planting a binary we would later exec.
    mkdir -p "$_wd_bindir" || { echo "warden: cannot create $_wd_bindir" >&2; exit 1; }
    chmod 700 "$HOME/.warden" "$HOME/.warden/bin" "$_wd_bindir" 2>/dev/null || true

    _wd_tmp=$(mktemp -d "${TMPDIR:-/tmp}/warden.XXXXXX") || { echo "warden: mktemp failed" >&2; exit 1; }
    trap 'rm -rf "$_wd_tmp"' EXIT INT TERM

    echo "warden: fetching pinned binary $_wd_ver ($_wd_os/$_wd_arch)…" >&2
    _wd_fetch "$_wd_base/$_wd_archive"      "$_wd_tmp/$_wd_archive"      || { echo "warden: download failed ($_wd_base/$_wd_archive)" >&2; exit 1; }
    _wd_fetch "$_wd_base/checksums.txt" "$_wd_tmp/checksums.txt" || { echo "warden: checksums download failed ($_wd_base/checksums.txt)" >&2; exit 1; }

    # Fail closed: the archive digest MUST match the one published for this exact
    # release tag before we make anything executable.
    _wd_published=$(awk -v f="$_wd_archive" '$2==f {print $1}' "$_wd_tmp/checksums.txt" | head -n1)
    [ -n "$_wd_published" ] || { echo "warden: no checksum for $_wd_archive in checksums.txt — refusing to run" >&2; exit 1; }
    _wd_download=$(_wd_sha256 "$_wd_tmp/$_wd_archive")
    if [ "$_wd_published" != "$_wd_download" ]; then
      echo "warden: CHECKSUM MISMATCH for $_wd_archive" >&2
      echo "warden:   expected $_wd_published" >&2
      echo "warden:   got      $_wd_download" >&2
      echo "warden: refusing to execute an unverified binary" >&2
      exit 1
    fi

    # Verified — now (and only now) extract, record the binary's own digest for
    # future re-verification, mark executable, and install into the cache.
    case "$_wd_ext" in
      zip) unzip -q "$_wd_tmp/$_wd_archive" "$_wd_exe" -d "$_wd_tmp" ;;
      *)   tar -xzf "$_wd_tmp/$_wd_archive" -C "$_wd_tmp" "$_wd_exe" ;;
    esac || { echo "warden: extract failed ($_wd_archive)" >&2; exit 1; }
    _wd_sha256 "$_wd_tmp/$_wd_exe" > "$_wd_tmp/warden.sha256"
    chmod +x "$_wd_tmp/$_wd_exe"
    mv -f "$_wd_tmp/$_wd_exe"      "$_wd_bin"
    mv -f "$_wd_tmp/warden.sha256" "$_wd_sha_file"
    rm -rf "$_wd_tmp"; trap - EXIT INT TERM
  fi
fi

# Preflight: a binary that can't start (Gatekeeper-quarantined, corrupt, blocked)
# hangs on exec and would wedge every commit/push. Time-box a trivial version
# call so a broken binary fails fast with an actionable message instead.
_wd_timeout() {
  _wd_t=$1; shift
  if command -v timeout  >/dev/null 2>&1; then timeout  "$_wd_t" "$@"; return $?; fi
  if command -v gtimeout >/dev/null 2>&1; then gtimeout "$_wd_t" "$@"; return $?; fi
  if command -v perl     >/dev/null 2>&1; then
    perl -e '$t=shift; $SIG{ALRM}=sub{exit 124}; alarm $t; exit(system(@ARGV) >> 8)' "$_wd_t" "$@"; return $?
  fi
  "$@"  # no timeout tool available — best effort
}
_wd_ver_out=$(_wd_timeout 15 "$_wd_bin" --version 2>/dev/null)
_wd_ver_rc=$?
# 124 is the timeout convention (and what the perl fallback raises): the call
# did not finish, which is NOT the same as the binary being broken. A loaded
# machine can blow a 15s budget with a perfectly good binary, and telling that
# developer to strip a quarantine attribute sends them to fix something that
# was never wrong. Both still fail closed — an unverified binary does not run
# the gate — but they must not be given the same cause.
if [ $_wd_ver_rc -eq 124 ]; then
  echo "warden: '$_wd_bin' did not answer --version within 15s, so it could not be checked." >&2
  echo "warden: a heavily loaded machine is the usual reason; retrying is normally enough." >&2
  echo "warden: to commit once without the gate: git commit --no-verify" >&2
  exit 1
elif [ $_wd_ver_rc -ne 0 ]; then
  echo "warden: '$_wd_bin' is installed but not runnable (Gatekeeper-quarantined, corrupt, or blocked)." >&2
  echo "warden: fix it (macOS: xattr -dr com.apple.quarantine \"$_wd_bin\"; or reinstall), then retry." >&2
  echo "warden: to commit once without the gate: git commit --no-verify" >&2
  exit 1
fi

# Report version-pin skew. Only a PATH binary can diverge — the cached branch
# fetched exactly $_wd_ver — so the check is scoped there. The preflight already
# paid for the --version call; reuse its output rather than exec'ing twice.
# "warden 0.18.16" -> "0.18.16".
if [ "$_wd_from_path" = 1 ] && [ -n "$_wd_ver" ]; then
  _wd_running=${_wd_ver_out##* }
  if [ -n "$_wd_running" ] && [ "$_wd_running" != "$_wd_ver" ]; then
    echo "warden: hook pins $_wd_ver, PATH has $_wd_running — running $_wd_running" >&2
  fi
fi

exec "$_wd_bin" run "$_wd_hook"%s
`, managedMarker, version, hook, version, releaseRepo, releaseRepo, existingArgs(existing))
}

// keptSuffix names the hook that was there before warden, beside the shim
// (#559). The file's presence is the arrangement: every shim warden writes
// while it is there runs it.
const keptSuffix = ".before-warden"

// existingArgs hands the kept hook and git's own arguments to warden. A warden
// too old to know the flag refuses it and stops, so an outdated binary cannot
// leave the hook out unnoticed.
func existingArgs(existing bool) string {
	if !existing {
		return ""
	}
	return ` --existing-hook "$0` + keptSuffix + `" -- "$@"`
}

// KeptPath is where the hook that was there before warden is kept.
func KeptPath(gitDir string, h domain.Hook) string {
	return filepath.Join(gitDir, "hooks", string(h)+keptSuffix)
}

// Kept is what became of the hook that was there before warden.
type Kept string

// States of a kept hook. The empty value means there is none.
const (
	// KeptRuns: the shim runs it.
	KeptRuns Kept = "runs"
	// KeptIgnored: it is there and the shim does not run it, because an older
	// warden wrote the shim.
	KeptIgnored Kept = "ignored"
	// KeptMissing: the shim names it and it is gone.
	KeptMissing Kept = "missing"
)

// KeptHooks reports the kept hooks beside warden's shims.
func KeptHooks(gitDir string) map[domain.Hook]Kept {
	out := map[domain.Hook]Kept{}
	for _, h := range domain.AllHooks {
		data, err := os.ReadFile(filepath.Join(gitDir, "hooks", string(h)))
		if err != nil || !strings.Contains(string(data), managedMarker) {
			continue
		}
		called := strings.Contains(string(data), existingArgs(true))
		_, err = os.Lstat(KeptPath(gitDir, h))
		switch {
		case called && err == nil:
			out[h] = KeptRuns
		case called:
			out[h] = KeptMissing
		case err == nil:
			out[h] = KeptIgnored
		}
	}
	return out
}

// Install writes shims for the given hooks under .git/hooks, making them
// executable. version is baked into each shim so the gate is pinned. It refuses
// to overwrite an existing hook Warden does not manage, surfacing the conflict
// rather than silently replacing the user's script.
//
// Every hook is checked before any is written. Checking as it went used to
// leave the earlier ones behind: a foreign pre-push failed the call after
// warden's pre-commit was already installed, and that shim then reported on
// every commit that the rest "run at pre-push" — where warden was not.
//
// With keep, a hook that is not warden's is renamed, unchanged, and the shim
// runs it (#559).
func Install(gitDir string, hooks []domain.Hook, version string, keep bool) error {
	if err := Check(gitDir, hooks, keep); err != nil {
		return err
	}
	dir := filepath.Join(gitDir, "hooks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create hooks dir: %w", err)
	}
	for _, h := range hooks {
		if err := installOne(gitDir, dir, h, version); err != nil {
			return err
		}
	}
	return nil
}

// installOne keeps a hook that is not warden's and writes the shim. If the
// shim cannot be written the hook goes back, so git still runs it.
func installOne(gitDir, dir string, h domain.Hook, version string) error {
	path, kept := filepath.Join(dir, string(h)), KeptPath(gitDir, h)
	data, err := os.ReadFile(path)
	foreign := err == nil && !strings.Contains(string(data), managedMarker)
	if foreign {
		if err := os.Rename(path, kept); err != nil {
			return fmt.Errorf("keep the existing %s hook: %w", h, err)
		}
	}
	_, err = os.Lstat(kept)
	if err := writeHook(dir, h, version, err == nil); err != nil {
		if foreign {
			err = errors.Join(err, os.Rename(kept, path))
		}
		return err
	}
	return nil
}

// Check reports whether Install could write every given hook without replacing
// a script warden does not manage. It writes nothing, so a caller with other
// state to change can ask first and change nothing on a refusal. With keep, a
// hook that is not warden's is accepted when it can be kept and run.
func Check(gitDir string, hooks []domain.Hook, keep bool) error {
	for _, h := range hooks {
		path := filepath.Join(gitDir, "hooks", string(h))
		if KeptHooks(gitDir)[h] == KeptMissing {
			return missingKept(gitDir, h)
		}
		existing, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read existing %s hook: %w", h, err)
		}
		if !strings.Contains(string(existing), managedMarker) {
			if !keep {
				return fmt.Errorf("%s already exists and is not warden-managed; refusing to overwrite. Pass --keep-existing to run it next to warden", path)
			}
			if err := existinghook.Check(path); err != nil {
				return fmt.Errorf("cannot keep the existing %s hook: %w", h, err)
			}
			// When its configuration has changed, `lefthook run` puts its own
			// hooks in place of warden's, and the gate is gone in silence.
			if bytes.Contains(bytes.ToLower(existing), []byte("lefthook")) {
				return fmt.Errorf("cannot keep the existing %s hook: it runs Lefthook, which would replace warden's hooks with its own. Use `warden import`, which runs Lefthook's hooks as a step, and `lefthook uninstall`", h)
			}
			if _, err := os.Lstat(KeptPath(gitDir, h)); !os.IsNotExist(err) {
				return fmt.Errorf("cannot keep the existing %s hook: %s is already there; move one of the two away first", h, KeptPath(gitDir, h))
			}
		}
	}
	return nil
}

// missingKept refuses to go on without a hook the shim names: rewriting or
// removing the shim would drop it in silence.
func missingKept(gitDir string, h domain.Hook) error {
	path := filepath.Join(gitDir, "hooks", string(h))
	return fmt.Errorf("the %s hook that was here before warden is missing: %s. Put it back, or delete %s to do without it", h, KeptPath(gitDir, h), path)
}

func writeHook(dir string, h domain.Hook, version string, existing bool) error {
	path := filepath.Join(dir, string(h))
	if err := os.WriteFile(path, []byte(shim(h, version, existing)), 0o755); err != nil {
		return fmt.Errorf("write %s hook: %w", h, err)
	}
	return nil
}

// Remove deletes a Warden-managed hook shim. A non-managed or absent file is
// left untouched, so disabling never destroys a user's own hook. A hook kept
// from before warden takes the shim's place again, by one rename (#559).
func Remove(gitDir string, h domain.Hook) error {
	path := filepath.Join(gitDir, "hooks", string(h))
	existing, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !strings.Contains(string(existing), managedMarker) {
		return fmt.Errorf("%s is not warden-managed; leaving it in place", path)
	}
	switch KeptHooks(gitDir)[h] {
	case KeptMissing:
		return missingKept(gitDir, h)
	case KeptRuns, KeptIgnored:
		return os.Rename(KeptPath(gitDir, h), path)
	}
	return os.Remove(path)
}

// Installed reports which hooks currently have a Warden-managed shim.
func Installed(gitDir string) map[domain.Hook]bool {
	out := map[domain.Hook]bool{}
	for _, h := range domain.AllHooks {
		path := filepath.Join(gitDir, "hooks", string(h))
		if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), managedMarker) {
			out[h] = true
		}
	}
	return out
}

// pinnedPrefix is the shim line carrying the version a hook was installed at.
const pinnedPrefix = "# pinned: "

// Pinned reports the version baked into each installed Warden-managed shim,
// keyed by hook. A hook that is absent, unmanaged, or carries no pin line is
// simply omitted — the pin is diagnostic, so an unreadable one is silence, not
// an error. Reading it back out is what lets a surface like `warden status`
// show pin-vs-running skew before it turns into a "works on my machine".
func Pinned(gitDir string) map[domain.Hook]string {
	out := map[domain.Hook]string{}
	for _, h := range domain.AllHooks {
		data, err := os.ReadFile(filepath.Join(gitDir, "hooks", string(h)))
		if err != nil || !strings.Contains(string(data), managedMarker) {
			continue
		}
		if v := pinnedVersion(string(data)); v != "" {
			out[h] = v
		}
	}
	return out
}

// pinnedVersion extracts the "# pinned: <version>" value from a shim body.
func pinnedVersion(body string) string {
	for line := range strings.SplitSeq(body, "\n") {
		if rest, ok := strings.CutPrefix(line, pinnedPrefix); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}
