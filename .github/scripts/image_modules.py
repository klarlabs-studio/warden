"""Decide whether the pinned Linux test image can run a commit's tests.

The image bakes the module cache of the commit it was built from (its
publication receipt's source_commit) and runs with GOPROXY=off. A commit whose
modules differ cannot build offline in it: the run fails with "module lookup
disabled by GOPROXY=off" before a single test executes. Such a commit runs the
shared workflow's ordinary host tests instead, with module downloads.

The comparison is the module set the image baked:

* go.sum must be byte-identical to the source commit's;
* go.mod must be identical apart from its `toolchain` line. With
  GOTOOLCHAIN=local the image always runs its own Go, so that line does not
  change what the image can build. Every other change, including the `go`
  line, requirements, replacements and exclusions, counts.

Anything that cannot be established (an unreadable receipt, a receipt for
another image, a source commit that is not available) also selects the host,
which runs the full suite; it never selects the image on a guess.

The command line takes no output path. The decision goes to the file Actions
names in GITHUB_OUTPUT, and --repo and --receipt must resolve, symlinks
included, inside GITHUB_WORKSPACE; relative paths are taken from it. A run
without either variable, or with a path outside the workspace, fails instead of
deciding.
"""
import argparse
import json
import os
import re
import subprocess
import sys
from pathlib import Path

SHA = re.compile(r"^[0-9a-f]{40}$")


def _show(repo, rev, path):
    result = subprocess.run(["git", "-C", str(repo), "show", f"{rev}:{path}"],
                            capture_output=True, check=False)
    return result.stdout if result.returncode == 0 else None


def _module_set(go_mod):
    return [line for line in go_mod.splitlines() if not line.strip().startswith(b"toolchain ")]


def decide(repo, receipt_path, image):
    """Return (container, reason) for the commit checked out in repo."""
    try:
        receipt = json.loads(Path(receipt_path).read_text(encoding="utf-8"))
    except (OSError, ValueError) as err:
        return False, f"publication receipt unreadable: {err}"
    if not isinstance(receipt, dict) or receipt.get("registry_reference") != image:
        return False, "publication receipt does not describe the contract image"
    source = receipt.get("source_commit")
    if not isinstance(source, str) or not SHA.match(source):
        return False, "publication receipt has no source commit"
    baked = {name: _show(repo, source, name) for name in ("go.mod", "go.sum")}
    current = {name: _show(repo, "HEAD", name) for name in ("go.mod", "go.sum")}
    if None in baked.values():
        return False, f"image source commit {source} is not available"
    if None in current.values():
        return False, "commit has no go.mod or go.sum"
    if current["go.sum"] != baked["go.sum"]:
        return False, f"go.sum differs from the image's source commit {source[:12]}"
    if _module_set(current["go.mod"]) != _module_set(baked["go.mod"]):
        return False, f"go.mod differs from the image's source commit {source[:12]} beyond its toolchain line"
    return True, f"modules match the image's source commit {source[:12]}"


class UsageError(Exception):
    """The run is misconfigured; no decision is made."""


def _environment_path(name):
    value = os.environ.get(name, "")
    if not value:
        raise UsageError(f"{name} is not set; run this from a GitHub Actions step")
    return Path(value)


def _confined(path, workspace):
    """Resolve path (relative to workspace) and refuse anything outside it."""
    resolved = (workspace / path).resolve()
    if not resolved.is_relative_to(workspace):
        raise UsageError(f"{path} resolves outside the workspace {workspace}")
    return resolved


def main(argv=None, out=sys.stdout):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--repo", required=True, help="repository, inside GITHUB_WORKSPACE")
    parser.add_argument("--receipt", required=True, help="publication receipt, inside GITHUB_WORKSPACE")
    parser.add_argument("--image", required=True)
    args = parser.parse_args(argv)
    try:
        workspace = _environment_path("GITHUB_WORKSPACE").resolve()
        output = _environment_path("GITHUB_OUTPUT")
        repo = _confined(args.repo, workspace)
        receipt = _confined(args.receipt, workspace)
    except UsageError as err:
        print(f"::error title=Module check misconfigured::{err}", file=out)
        return 2
    container, reason = decide(repo, receipt, args.image)
    if container:
        print(f"Tests run in the pinned image: {reason}.", file=out)
    else:
        print(f"::notice title=Tests run on the host::{reason}; the pinned image cannot build this commit offline.", file=out)
    with output.open("a", encoding="utf-8") as f:
        f.write(f"container={'true' if container else 'false'}\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
