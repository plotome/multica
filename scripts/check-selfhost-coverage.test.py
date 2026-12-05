#!/usr/bin/env python3
"""Exercise the review gate on committed Git fixtures."""

import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


CHECK = Path(__file__).resolve().with_name("check-selfhost-coverage.py")


class CoverageTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.repo = Path(tmp.name)
        self.git("init", "-q")
        self.git("config", "user.name", "Coverage Fixture")
        self.git("config", "user.email", "coverage@example.invalid")
        self.write("server/migrations/001_issue.up.sql", "SELECT 1;\n")
        self.write("server/example.go", "package example\n")
        self.running = self.commit()
        self.ledger = self.repo / "ledger.json"

    def git(self, *args):
        return subprocess.check_output(["git", *args], cwd=self.repo, text=True).strip()

    def write(self, path, content):
        path = self.repo / path
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content, encoding="utf-8")

    def commit(self):
        self.git("add", "--", "server", *(["selfhost"] if (self.repo / "selfhost").exists() else []))
        self.git("-c", "core.hooksPath=/dev/null", "commit", "-qm", "fixture")
        return self.git("rev-parse", "HEAD")

    def run_gate(self, fork, *flags, upstream=None):
        return subprocess.run(
            [sys.executable, str(CHECK), "--upstream", upstream or self.running,
             "--fork", fork, "--current", self.running, "--output", str(self.ledger), *flags],
            cwd=self.repo, capture_output=True, text=True,
        )

    def fixture_fork(self, *, unknown=False, edited_migration=False):
        self.git("mv", "server/migrations/001_issue.up.sql", "server/migrations/003_issue.up.sql")
        if edited_migration:
            self.write("server/migrations/003_issue.up.sql", "SELECT 2;\n")
        self.write("server/migrations/001_fork.up.sql", "SELECT 1;\n")
        self.git("mv", "server/example.go", "server/new\tname.go")
        self.write("selfhost/patches.json", '{"schema_version": 1, "patches": [{"id": "example"}]}')
        self.write("selfhost/review-paths.json", json.dumps({
            "example": ["server/example.go", "server/new\tname.go", "server/migrations/001_fork.up.sql"],
            "selfhost-integrity-and-build": ["selfhost/patches.json", "selfhost/review-paths.json"],
        }))
        if unknown:
            self.write("server/unregistered.go", "package example\n")
        return self.commit()

    def test_rename_and_logical_migration_mapping(self):
        fork = self.fixture_fork()
        result = self.run_gate(fork)
        self.assertEqual(result.returncode, 0, result.stderr)
        report = json.loads(self.ledger.read_text())
        self.assertEqual(report["commits"]["fork"], fork)
        self.assertEqual(report["fork_migration_counts"], {"added": 1, "renumbered": 1})
        rename = next(p for p in report["base_to_fork"]["paths"] if p["before"] == "server/example.go")
        self.assertEqual(rename["after"], "server/new\tname.go")
        self.assertEqual(rename["groups_by_side"], {"before": ["example"], "after": ["example"]})
        self.assertEqual(self.run_gate(fork, "--verify").returncode, 0)
        self.ledger.write_text("{}", encoding="utf-8")
        self.assertNotEqual(self.run_gate(fork, "--verify").returncode, 0)

    def test_unregistered_handwritten_path_fails_and_preserves_previous_report(self):
        self.ledger.write_text('{"previous": true}', encoding="utf-8")
        result = self.run_gate(self.fixture_fork(unknown=True))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("unregistered fork paths:\n- server/unregistered.go", result.stderr)
        self.assertEqual(json.loads(self.ledger.read_text()), {"previous": True})

    def test_renumbered_migration_with_sql_changes_requires_coverage(self):
        result = self.run_gate(self.fixture_fork(edited_migration=True))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("003_issue.up.sql", result.stderr)

    def test_unknown_commit_or_missing_artifact_fails(self):
        fork = self.fixture_fork()
        self.assertNotEqual(self.run_gate(fork, upstream="a" * 40).returncode, 0)
        self.assertNotEqual(self.run_gate(fork, "--verify").returncode, 0)

    def test_upstream_only_paths_do_not_require_fork_registration(self):
        fork = self.fixture_fork()
        self.git("checkout", "-qb", "upstream-fixture", self.running)
        self.write("server/upstream.go", "package upstream\n")
        upstream = self.commit()
        result = self.run_gate(fork, upstream=upstream)
        self.assertEqual(result.returncode, 0, result.stderr)
        report = json.loads(self.ledger.read_text())
        self.assertIn("server/upstream.go", [p["before"] for p in report["upstream_to_fork"]["paths"]])
        self.assertNotIn("server/upstream.go", [p["before"] for p in report["base_to_fork"]["paths"]])


if __name__ == "__main__":
    unittest.main()
