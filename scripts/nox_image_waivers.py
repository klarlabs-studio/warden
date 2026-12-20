#!/usr/bin/env python3
"""Drop .nox/baseline.json waivers that a base-image change made obsolete.

A waiver is removed only when both scans agree it is obsolete:

  * in the scan from BEFORE the image change, its fingerprint was a finding
    located at the image (--image, the Dockerfile whose FROM nox analyses),
    so it was an image waiver; and
  * in the scan from AFTER the change, its finding is not reported
    anywhere, so it no longer suppresses anything.

"Its finding" is identity, not fingerprint: nox 1.72.0 reports the same
advisory under a different fingerprint when a live lookup returns different
metadata (fixed_in present or not), so for an advisory the finding is the
rule, file, ecosystem, package and vuln_id, read from the BEFORE scan; for
anything else it is the fingerprint.

Every other entry stays: a waiver whose finding still appears (expat, until a
base ships the fix), and a stale waiver that was never an image finding,
which is not this tool's to judge. nox has no remove-only baseline command
(`nox baseline update` also adds every unwaived finding), so the edit is made
here, as a deletion of the removed entries' exact text: nothing else in the
file changes, and the result must parse to exactly the kept entries.

Usage:
  python3 -I scripts/nox_image_waivers.py --baseline .nox/baseline.json \\
      --before before.json --after after.json \\
      --image .github/warden/linux-test/Dockerfile [--write] [--allow-dir DIR]

Every path must resolve inside the repository or an --allow-dir.

Without --write it prints what it would remove and changes nothing.
"""
import argparse
import json
import os
import sys

# The repository this script belongs to: its default and only implicit
# allowed directory for the files it reads and writes.
REPO_ROOT = os.path.realpath(os.path.join(os.path.dirname(os.path.abspath(__file__)), os.pardir))


def fingerprints(scan, path=None):
    return {f["Fingerprint"] for f in scan["findings"]
            if path is None or f["Location"]["FilePath"] == path}


def identity(f):
    """What a finding is, independent of metadata a lookup may change."""
    m = f.get("Metadata") or {}
    if m.get("vuln_id"):
        return (f["RuleID"], f["Location"]["FilePath"], m.get("ecosystem"), m.get("package"), m["vuln_id"])
    return ("fingerprint", f["Fingerprint"])


def select(entries, before, after, image):
    """The entries that were image findings before and are no finding after."""
    was_image = {f["Fingerprint"]: identity(f) for f in before["findings"]
                 if f["Location"]["FilePath"] == image}
    still_found = {identity(f) for f in after["findings"]}
    return [e for e in entries
            if e["fingerprint"] in was_image and was_image[e["fingerprint"]] not in still_found]


def remove(text, drop):
    """Delete the entries whose fingerprint is in drop from the baseline text."""
    doc = json.loads(text)
    decoder = json.JSONDecoder()
    start = text.index("[", text.index('"entries"')) + 1
    spans, pos = [], start
    for _ in doc["entries"]:
        obj_start = text.index("{", pos)
        obj, end = decoder.raw_decode(text, obj_start)
        line_start = text.rindex("\n", 0, obj_start) + 1
        spans.append((obj["fingerprint"], text[line_start:end]))
        pos = end
    close = text.index("]", pos)
    found = {fp for fp, _ in spans}
    missing = drop - found
    if missing:
        sys.exit(f"not in the baseline: {sorted(missing)}")
    kept = [chunk for fp, chunk in spans if fp not in drop]
    head = text[:start]
    tail = text[text.rindex("\n", 0, close) + 1:] if kept else text[close:]
    out = head + ("\n" + ",\n".join(kept) + "\n" if kept else "") + tail
    want = [e for e in doc["entries"] if e["fingerprint"] not in drop]
    if json.loads(out)["entries"] != want:
        sys.exit("internal error: the edited baseline does not hold exactly the kept entries")
    return out


def confined(path, allowed):
    """path, resolved (symlinks included), if it lies under one of allowed.

    Every file this script opens comes from its arguments, so each is
    resolved and refused unless it is inside the repository or a directory
    the caller names with --allow-dir: a mistyped or hostile argument cannot
    make it read or rewrite a file elsewhere (CWE-22)."""
    real = os.path.realpath(path)
    for root in allowed:
        root = os.path.realpath(root)
        if os.path.commonpath([real, root]) == root:
            return real
    sys.exit(f"refusing {path!r}: it resolves to {real}, outside {', '.join(allowed)}; "
             "pass --allow-dir DIR to read or write files there")


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    p.add_argument("--baseline", required=True)
    p.add_argument("--before", required=True, help="nox scan JSON from before the image change")
    p.add_argument("--after", required=True, help="nox scan JSON from after the image change")
    p.add_argument("--image", required=True, help="the Dockerfile path the image findings carry")
    p.add_argument("--write", action="store_true")
    p.add_argument("--allow-dir", action="append", default=[],
                   help="a directory outside the repository the files may be in (repeatable)")
    a = p.parse_args(argv)
    allowed = [REPO_ROOT, *a.allow_dir]
    baseline = confined(a.baseline, allowed)
    before_path = confined(a.before, allowed)
    after_path = confined(a.after, allowed)
    with open(baseline, encoding="utf-8") as fh:
        text = fh.read()
    with open(before_path, encoding="utf-8") as fh:
        before = json.load(fh)
    with open(after_path, encoding="utf-8") as fh:
        after = json.load(fh)
    entries = json.loads(text)["entries"]
    removed = select(entries, before, after, a.image)
    gone = {e["fingerprint"] for e in removed}
    kept_image = [e for e in entries if e["fingerprint"] in fingerprints(before, a.image) and e["fingerprint"] not in gone]
    print(f"{len(entries)} entries; removing {len(removed)}; "
          f"{len(kept_image)} image waivers are still reported and stay")
    for e in removed:
        print(f"  - {e['fingerprint']}  {e['reason'][:90]}")
    for e in kept_image:
        print(f"  = {e['fingerprint']}  {e['reason'][:90]}")
    if a.write and removed:
        out = remove(text, {e["fingerprint"] for e in removed})
        with open(baseline, "w", encoding="utf-8") as fh:
            fh.write(out)
    return 0


if __name__ == "__main__":
    sys.exit(main())
