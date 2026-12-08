"""Tests for the check that decides whether the pinned test image can run a commit."""
import importlib.util
import io
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

spec = importlib.util.spec_from_file_location("image_modules", Path(__file__).with_name("image_modules.py"))
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)

IMAGE = "ghcr.io/example/test@sha256:" + "b" * 64
GO_MOD = "module example.com/x\n\ngo 1.26.3\n\ntoolchain go1.26.10\n\nrequire example.com/dep v1.0.0\n"
GO_SUM = "example.com/dep v1.0.0 h1:abc=\nexample.com/dep v1.0.0/go.mod h1:def=\n"


def git(repo, *args):
    return subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True, text=True).stdout.strip()


class Repo:
    """A throwaway repository whose first commit is the image's source."""

    def __init__(self):
        self.dir = Path(tempfile.mkdtemp())
        git(self.dir, "init", "-q")
        git(self.dir, "config", "user.name", "warden-ci")
        git(self.dir, "config", "user.email", "warden-ci@invalid")
        self.commit(GO_MOD, GO_SUM)
        self.source = git(self.dir, "rev-parse", "HEAD")

    def commit(self, go_mod, go_sum):
        (self.dir / "go.mod").write_text(go_mod)
        (self.dir / "go.sum").write_text(go_sum)
        git(self.dir, "add", "go.mod", "go.sum")
        git(self.dir, "commit", "-q", "--allow-empty", "-m", "change")

    def receipt(self, source=None, image=IMAGE):
        path = self.dir / "publication.json"
        path.write_text(json.dumps({"version": 1, "source_commit": source or self.source,
                                    "registry_reference": image}))
        return path

    def decide(self, **receipt):
        return m.decide(self.dir, self.receipt(**receipt), IMAGE)


class DecideTest(unittest.TestCase):
    def test_unchanged_modules_run_in_the_image(self):
        repo = Repo()
        repo.commit(GO_MOD, GO_SUM)
        container, reason = repo.decide()
        self.assertTrue(container, reason)

    def test_toolchain_line_alone_does_not_change_the_module_set(self):
        repo = Repo()
        repo.commit(GO_MOD.replace("go1.26.10", "go1.26.11"), GO_SUM)
        self.assertTrue(repo.decide()[0])

    def test_changed_go_sum_runs_on_the_host(self):
        repo = Repo()
        repo.commit(GO_MOD.replace("v1.0.0", "v1.1.0"), GO_SUM.replace("v1.0.0", "v1.1.0"))
        container, reason = repo.decide()
        self.assertFalse(container)
        self.assertIn("go.sum", reason)

    def test_changed_requirements_without_go_sum_change_run_on_the_host(self):
        repo = Repo()
        repo.commit(GO_MOD + "\nreplace example.com/dep => ../dep\n", GO_SUM)
        container, reason = repo.decide()
        self.assertFalse(container)
        self.assertIn("go.mod", reason)

    def test_go_directive_change_runs_on_the_host(self):
        # The image's Go runs with GOTOOLCHAIN=local; a newer go line needs a newer image.
        repo = Repo()
        repo.commit(GO_MOD.replace("go 1.26.3", "go 1.27.0"), GO_SUM)
        self.assertFalse(repo.decide()[0])

    def test_receipt_for_another_image_runs_on_the_host(self):
        repo = Repo()
        container, reason = repo.decide(image="ghcr.io/example/other@sha256:" + "c" * 64)
        self.assertFalse(container)
        self.assertIn("receipt", reason)

    def test_unknown_source_commit_runs_on_the_host(self):
        repo = Repo()
        for source in ["f" * 40, "not-a-sha", ""]:
            with self.subTest(source=source):
                self.assertFalse(m.decide(repo.dir, repo.receipt(source=source or "x"), IMAGE)[0])

    def test_unreadable_receipt_runs_on_the_host(self):
        repo = Repo()
        bad = repo.dir / "bad.json"
        bad.write_text("{")
        self.assertFalse(m.decide(repo.dir, bad, IMAGE)[0])
        self.assertFalse(m.decide(repo.dir, repo.dir / "missing.json", IMAGE)[0])


class CliTest(unittest.TestCase):
    """The command line takes no output path: Actions names it in GITHUB_OUTPUT."""

    def setUp(self):
        self.repo = Repo()
        self.out_file = self.repo.dir / "out"
        self.env = {"GITHUB_WORKSPACE": str(self.repo.dir), "GITHUB_OUTPUT": str(self.out_file)}

    def run_main(self, args, env=None):
        with mock.patch.dict(os.environ, env if env is not None else self.env, clear=True):
            return m.main(args, io.StringIO())

    def args(self, repo=".", receipt="publication.json"):
        self.repo.receipt()
        return ["--repo", repo, "--receipt", receipt, "--image", IMAGE]

    def test_writes_the_decision_to_github_output(self):
        self.assertEqual(self.run_main(self.args()), 0)
        self.assertEqual(self.out_file.read_text(), "container=true\n")
        self.repo.commit(GO_MOD, GO_SUM + "example.com/new v1.0.0 h1:x=\n")
        self.assertEqual(self.run_main(self.args()), 0)
        self.assertEqual(self.out_file.read_text(), "container=true\ncontainer=false\n")

    def test_paths_resolve_under_the_workspace(self):
        self.assertEqual(self.run_main(self.args(repo=str(self.repo.dir),
                                                 receipt=str(self.repo.dir / "publication.json"))), 0)
        self.assertEqual(self.out_file.read_text(), "container=true\n")

    def test_output_path_is_not_an_argument(self):
        with self.assertRaises(SystemExit):
            self.run_main(self.args() + ["--github-output", str(self.out_file)])
        self.assertFalse(self.out_file.exists())

    def test_fails_without_github_output(self):
        env = {"GITHUB_WORKSPACE": str(self.repo.dir)}
        for value in (None, ""):
            with self.subTest(value=value):
                if value is not None:
                    env["GITHUB_OUTPUT"] = value
                self.assertNotEqual(self.run_main(self.args(), env), 0)

    def test_fails_without_workspace(self):
        self.assertNotEqual(self.run_main(self.args(), {"GITHUB_OUTPUT": str(self.out_file)}), 0)
        self.assertFalse(self.out_file.exists())

    def test_refuses_paths_outside_the_workspace(self):
        outside = Path(tempfile.mkdtemp())
        (outside / "publication.json").write_text("{}")
        (self.repo.dir / "link").symlink_to(outside)
        cases = {
            "repo above the workspace": self.args(repo=".."),
            "absolute repo elsewhere": self.args(repo=str(outside)),
            "receipt through ..": self.args(receipt="../publication.json"),
            "receipt through a symlink": self.args(receipt="link/publication.json"),
        }
        for name, args in cases.items():
            with self.subTest(name):
                self.assertNotEqual(self.run_main(args), 0)
                self.assertFalse(self.out_file.exists())


if __name__ == "__main__":
    unittest.main()
