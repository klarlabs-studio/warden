"""Verify the CI plan artifact before ci-shadow reads it.

ci-shadow measures a completed CI run against the plan that run captured. The
plan arrives as an artifact of a run that also executed candidate code, so it
is checked before any of it is read:

* exactly one live artifact carries the expected name, with a sha256 digest;
* the downloaded archive hashes to that digest (the digest upload-artifact
  recorded, and the subject the capture job attested; the attestation itself
  is checked by `gh attestation verify` in the workflow);
* the archive holds exactly plan.json and capture.json, top level, bounded.

Any failure raises VerificationError. The workflow then falls back to its
retrospective plan instead of using unverified data. The command line reads
and writes only inside $RUNNER_TEMP, where the workflow keeps all of it.
"""
import argparse
import hashlib
import json
import os
import re
import sys
import zipfile
from pathlib import Path

EXPECTED_MEMBERS = frozenset({"plan.json", "capture.json"})
MAX_MEMBER_BYTES = 8 << 20
DIGEST = re.compile(r"^sha256:[0-9a-f]{64}$")


class VerificationError(Exception):
    """The artifact cannot be trusted as the run's captured plan."""


def select(pages, name):
    """Return (id, digest) of the single live artifact called name, or None."""
    matches = [a for page in pages for a in page.get("artifacts", []) if a.get("name") == name]
    if not matches:
        return None
    if len(matches) != 1:
        raise VerificationError(f"{len(matches)} artifacts are named {name}")
    found = matches[0]
    if found.get("expired") is not False:
        raise VerificationError(f"{name} has expired")
    digest = found.get("digest")
    if not isinstance(digest, str) or not DIGEST.match(digest):
        raise VerificationError(f"{name} has no sha256 digest")
    return found["id"], digest


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return "sha256:" + h.hexdigest()


def verify_and_extract(zip_path, digest, dest):
    """Check zip_path against digest and its members, then extract to dest."""
    actual = sha256_file(zip_path)
    if actual != digest:
        raise VerificationError(f"archive digest {actual} does not match {digest}")
    with zipfile.ZipFile(zip_path) as zf:
        members = zf.infolist()
        names = [m.filename for m in members]
        if sorted(names) != sorted(EXPECTED_MEMBERS) or len(set(names)) != len(names):
            raise VerificationError(f"unexpected archive members {sorted(names)}")
        for m in members:
            if m.is_dir() or m.file_size > MAX_MEMBER_BYTES:
                raise VerificationError(f"refusing member {m.filename}")
        dest = Path(dest)
        dest.mkdir(parents=True)
        for m in members:
            data = zf.read(m)
            if len(data) > MAX_MEMBER_BYTES:
                raise VerificationError(f"refusing member {m.filename}")
            (dest / m.filename).write_bytes(data)


def confined(path):
    """Resolve path, refusing anything outside $RUNNER_TEMP."""
    root = os.environ.get("RUNNER_TEMP")
    if not root:
        raise VerificationError("RUNNER_TEMP is not set")
    base = Path(root).resolve()
    resolved = Path(path).resolve()
    if not resolved.is_relative_to(base):
        raise VerificationError(f"{path} is outside RUNNER_TEMP")
    return resolved


def main(argv=None, out=sys.stdout):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = parser.add_subparsers(dest="cmd", required=True)
    s = sub.add_parser("select", help="print '<id> <digest>' of the artifact, or nothing if absent")
    s.add_argument("--artifacts", required=True)
    s.add_argument("--name", required=True)
    x = sub.add_parser("extract", help="verify the archive digest and members, then extract")
    x.add_argument("--zip", required=True)
    x.add_argument("--digest", required=True)
    x.add_argument("--dest", required=True)
    args = parser.parse_args(argv)
    try:
        if args.cmd == "select":
            found = select(json.loads(confined(args.artifacts).read_text(encoding="utf-8")), args.name)
            if found:
                print(f"{found[0]} {found[1]}", file=out)
        else:
            verify_and_extract(confined(args.zip), args.digest, confined(args.dest))
    except VerificationError as err:
        print(f"plan artifact rejected: {err}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
