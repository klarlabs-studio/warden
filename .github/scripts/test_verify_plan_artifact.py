"""Tests for the plan-artifact verifier ci-shadow runs before reading a plan."""
import hashlib
import importlib.util
import io
import json
import os
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("verify_plan_artifact", Path(__file__).with_name("verify_plan_artifact.py"))
v = importlib.util.module_from_spec(spec)
spec.loader.exec_module(v)

NAME = "warden-ci-plan-123-1"


def make_zip(files):
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as zf:
        for name, data in files.items():
            zf.writestr(name, data)
    return buf.getvalue()


def digest_of(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def listing(*artifacts):
    # gh api --paginate --slurp yields a list of pages.
    return [{"artifacts": list(artifacts)}]


def artifact(name=NAME, expired=False, digest="sha256:" + "a" * 64, ident=7):
    return {"id": ident, "name": name, "expired": expired, "digest": digest}


class SelectTest(unittest.TestCase):
    def test_absent_artifact_is_none(self):
        self.assertIsNone(v.select(listing(artifact(name="other")), NAME))

    def test_single_live_artifact_returns_id_and_digest(self):
        self.assertEqual(v.select(listing(artifact()), NAME), (7, "sha256:" + "a" * 64))

    def test_duplicate_name_is_refused(self):
        with self.assertRaises(v.VerificationError):
            v.select(listing(artifact(ident=1), artifact(ident=2)), NAME)

    def test_expired_artifact_is_refused(self):
        with self.assertRaises(v.VerificationError):
            v.select(listing(artifact(expired=True)), NAME)

    def test_missing_or_malformed_digest_is_refused(self):
        for digest in [None, "", "sha256:xyz", "md5:" + "a" * 32, "sha256:" + "A" * 64]:
            with self.subTest(digest=digest):
                with self.assertRaises(v.VerificationError):
                    v.select(listing(artifact(digest=digest)), NAME)


class VerifyAndExtractTest(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.good = make_zip({"plan.json": b"{}", "capture.json": b"{}"})

    def write(self, data):
        path = self.tmp / "plan.zip"
        path.write_bytes(data)
        return path

    def test_matching_digest_extracts_exactly_the_plan_files(self):
        dest = self.tmp / "out"
        v.verify_and_extract(self.write(self.good), digest_of(self.good), dest)
        self.assertEqual(sorted(p.name for p in dest.iterdir()), ["capture.json", "plan.json"])

    def test_digest_mismatch_extracts_nothing(self):
        dest = self.tmp / "out"
        other = make_zip({"plan.json": b'{"tampered":true}', "capture.json": b"{}"})
        with self.assertRaises(v.VerificationError):
            v.verify_and_extract(self.write(other), digest_of(self.good), dest)
        self.assertFalse(dest.exists())

    def test_unexpected_or_missing_members_are_refused(self):
        for files in [
            {"plan.json": b"{}"},
            {"plan.json": b"{}", "capture.json": b"{}", "extra.sh": b"echo"},
            {"../plan.json": b"{}", "capture.json": b"{}"},
            {"sub/plan.json": b"{}", "capture.json": b"{}"},
        ]:
            with self.subTest(files=sorted(files)):
                data = make_zip(files)
                with self.assertRaises(v.VerificationError):
                    v.verify_and_extract(self.write(data), digest_of(data), self.tmp / "out")

    def test_oversized_member_is_refused(self):
        data = make_zip({"plan.json": b" " * (v.MAX_MEMBER_BYTES + 1), "capture.json": b"{}"})
        with self.assertRaises(v.VerificationError):
            v.verify_and_extract(self.write(data), digest_of(data), self.tmp / "out")


class CliTest(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp()).resolve()
        env = patch.dict(os.environ, {"RUNNER_TEMP": str(self.tmp)})
        env.start()
        self.addCleanup(env.stop)

    def test_select_prints_id_and_digest_or_nothing(self):
        path = self.tmp / "artifacts.json"
        path.write_text(json.dumps(listing(artifact())))
        out = io.StringIO()
        self.assertEqual(v.main(["select", "--artifacts", str(path), "--name", NAME], out), 0)
        self.assertEqual(out.getvalue(), "7 sha256:" + "a" * 64 + "\n")
        path.write_text(json.dumps(listing()))
        out = io.StringIO()
        self.assertEqual(v.main(["select", "--artifacts", str(path), "--name", NAME], out), 0)
        self.assertEqual(out.getvalue(), "")

    def test_extract_verifies_and_writes_under_runner_temp(self):
        data = make_zip({"plan.json": b"{}", "capture.json": b"{}"})
        archive = self.tmp / "plan.zip"
        archive.write_bytes(data)
        dest = self.tmp / "original"
        self.assertEqual(v.main(["extract", "--zip", str(archive), "--digest", digest_of(data), "--dest", str(dest)]), 0)
        self.assertTrue((dest / "plan.json").is_file())

    def test_paths_outside_runner_temp_are_refused(self):
        outside = Path(tempfile.mkdtemp()).resolve() / "artifacts.json"
        outside.write_text(json.dumps(listing(artifact())))
        for argv in (["select", "--artifacts", str(outside), "--name", NAME],
                     ["select", "--artifacts", str(self.tmp / ".." / outside.parent.name / "artifacts.json"), "--name", NAME],
                     ["extract", "--zip", str(outside), "--digest", "sha256:" + "a" * 64, "--dest", str(self.tmp / "o")],
                     ["extract", "--zip", str(self.tmp / "z"), "--digest", "sha256:" + "a" * 64, "--dest", "/tmp/o"]):
            with self.subTest(argv=argv):
                self.assertEqual(v.main(argv, io.StringIO()), 1)

    def test_unset_runner_temp_is_refused(self):
        with patch.dict(os.environ, {}, clear=True):
            self.assertEqual(v.main(["select", "--artifacts", str(self.tmp / "a.json"), "--name", NAME], io.StringIO()), 1)


if __name__ == "__main__":
    unittest.main()
