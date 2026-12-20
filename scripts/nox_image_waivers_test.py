import json
import tempfile
import unittest
from pathlib import Path

import nox_image_waivers as waivers

IMAGE = ".github/warden/linux-test/Dockerfile"


def finding(fp, path=IMAGE):
    return {"Fingerprint": fp, "RuleID": "VULN-001", "Location": {"FilePath": path}}


def advisory(fp, vuln, fixed_in, path=IMAGE):
    f = finding(fp, path)
    f["Metadata"] = {"ecosystem": "debian:12", "package": "expat", "vuln_id": vuln, "fixed_in": fixed_in}
    return f


def entry(fp, reason, **extra):
    e = {"fingerprint": fp, "rule_id": "", "file_path": "", "severity": "", "reason": reason}
    e.update(extra)
    return e


class PruneTests(unittest.TestCase):
    def setUp(self):
        self.entries = [
            entry("fixed-in-base", "base advisory, fixed in the new base"),
            entry("expat", "expat, still in the new base", expires_at="2027-01-02T00:00:00Z"),
            entry("stale-elsewhere", "stale, but never an image finding"),
            entry("live-elsewhere", "still matched outside the image", rule_id="SEC-1", file_path="x.go"),
        ]
        self.before = {"findings": [finding("fixed-in-base"), finding("expat"), finding("live-elsewhere", "x.go")]}
        self.after = {"findings": [finding("expat"), finding("live-elsewhere", "x.go")]}

    def test_selects_only_image_findings_that_disappeared(self):
        removed = waivers.select(self.entries, self.before, self.after, IMAGE)
        self.assertEqual([e["fingerprint"] for e in removed], ["fixed-in-base"])

    def test_keeps_a_waiver_whose_finding_still_appears(self):
        removed = waivers.select(self.entries, self.before, self.after, IMAGE)
        self.assertNotIn("expat", [e["fingerprint"] for e in removed])

    def test_keeps_a_stale_waiver_that_was_never_an_image_finding(self):
        removed = waivers.select(self.entries, self.before, self.after, IMAGE)
        self.assertNotIn("stale-elsewhere", [e["fingerprint"] for e in removed])

    def test_keeps_a_waiver_whose_finding_was_outside_the_image(self):
        entries = self.entries + [entry("gone-elsewhere", "a source finding that was fixed")]
        before = {"findings": self.before["findings"] + [finding("gone-elsewhere", "x.go")]}
        removed = waivers.select(entries, before, self.after, IMAGE)
        self.assertNotIn("gone-elsewhere", [e["fingerprint"] for e in removed])

    # nox 1.72.0 reports the same advisory with a different fingerprint when
    # a live lookup returns different metadata (fixed_in present or not), as
    # DEBIAN-CVE-2026-117610 did between two scans minutes apart. The advisory
    # is still reported, so its waiver is not stale.
    def test_a_reported_advisory_with_a_new_fingerprint_is_not_gone(self):
        entries = [entry("old-fp", "expat waiver", expires_at="2027-01-02T00:00:00Z")]
        before = {"findings": [advisory("old-fp", "DEBIAN-CVE-2026-117610", "2.5.0-1+deb12u6")]}
        after = {"findings": [advisory("new-fp", "DEBIAN-CVE-2026-117610", None)]}
        self.assertEqual(waivers.select(entries, before, after, IMAGE), [])

    def test_an_advisory_no_longer_reported_is_gone(self):
        entries = [entry("libc-fp", "fixed in the new base")]
        before = {"findings": [advisory("libc-fp", "DEBIAN-CVE-2026-1", "6.1.195-1")]}
        after = {"findings": [advisory("other", "DEBIAN-CVE-2026-2", None)]}
        self.assertEqual([e["fingerprint"] for e in waivers.select(entries, before, after, IMAGE)], ["libc-fp"])

    def test_the_same_advisory_in_another_package_does_not_keep_a_waiver(self):
        entries = [entry("libc-fp", "fixed in the new base")]
        before = {"findings": [advisory("libc-fp", "DEBIAN-CVE-2026-1", "6.1.195-1")]}
        before["findings"][0]["Metadata"]["package"] = "linux-libc-dev"
        after = {"findings": [advisory("kernel", "DEBIAN-CVE-2026-1", None)]}
        after["findings"][0]["Metadata"]["package"] = "linux"
        self.assertEqual([e["fingerprint"] for e in waivers.select(entries, before, after, IMAGE)], ["libc-fp"])

    def test_a_finding_that_moved_elsewhere_is_not_gone(self):
        after = {"findings": self.after["findings"] + [finding("fixed-in-base", "go.mod")]}
        self.assertEqual(waivers.select(self.entries, self.before, after, IMAGE), [])

    def test_remove_deletes_exactly_those_entries_and_nothing_else(self):
        text = ('{\n  "schema_version": "1.0.0",\n  "entries": [\n'
                + ",\n".join("    " + json.dumps(e, indent=2).replace("\n", "\n    ") for e in self.entries)
                + "\n  ]\n}\n").replace('"<"', '"\\u003c"')
        out = waivers.remove(text, {"fixed-in-base", "stale-elsewhere"})
        self.assertEqual([e["fingerprint"] for e in json.loads(out)["entries"]], ["expat", "live-elsewhere"])
        kept = set(text.splitlines())
        self.assertTrue(all(line in kept for line in out.splitlines()), "remove only deletes lines")
        self.assertTrue(out.endswith("}\n"))

    def test_remove_refuses_a_fingerprint_it_cannot_find(self):
        text = json.dumps({"schema_version": "1.0.0", "entries": self.entries}, indent=2) + "\n"
        with self.assertRaises(SystemExit):
            waivers.remove(text, {"absent"})

    def test_remove_of_every_entry_leaves_an_empty_list(self):
        text = json.dumps({"schema_version": "1.0.0", "entries": self.entries[:1]}, indent=2) + "\n"
        self.assertEqual(json.loads(waivers.remove(text, {"fixed-in-base"}))["entries"], [])

    def test_main_writes_only_with_write(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            base = d / "baseline.json"
            base.write_text(json.dumps({"schema_version": "1.0.0", "entries": self.entries}, indent=2) + "\n")
            (d / "before.json").write_text(json.dumps(self.before))
            (d / "after.json").write_text(json.dumps(self.after))
            args = ["--baseline", str(base), "--before", str(d / "before.json"),
                    "--after", str(d / "after.json"), "--image", IMAGE]
            original = base.read_text()
            self.assertEqual(waivers.main(args), 0)
            self.assertEqual(base.read_text(), original, "a dry run writes nothing")
            self.assertEqual(waivers.main(args + ["--write"]), 0)
            self.assertNotIn("fixed-in-base", base.read_text())
            self.assertIn("expat", base.read_text())


if __name__ == "__main__":
    unittest.main()
