#!/usr/bin/env python3
"""Generate or verify the selfhost review ledger for three full commit IDs."""

import argparse
from collections import defaultdict
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


SHA = re.compile(r"[0-9a-f]{40}")
MIGRATION = re.compile(r"server/migrations/([0-9]+)_(.+\.(?:up|down)\.sql)")


def git(*args):
    return subprocess.run(["git", *args], check=True, stdout=subprocess.PIPE).stdout


def commit(value):
    if not SHA.fullmatch(value):
        raise ValueError(f"expected full commit SHA: {value}")
    if git("rev-parse", "--verify", value + "^{commit}").decode().strip() != value:
        raise ValueError(f"expected a commit object: {value}")
    return value


def paths_and_lines(old, new):
    common = ("diff", "--no-ext-diff", "--no-textconv", "--find-renames", "-l0")
    fields = iter(git(*common, "--name-status", "-z", old, new)
                  .decode(errors="surrogateescape").split("\0")[:-1])
    rows = []
    for status in fields:
        path = next(fields)
        if status.startswith("R"):
            before, after = path, next(fields)
        else:
            before = None if status == "A" else path
            after = None if status == "D" else path
        rows.append({"status": status, "before": before, "after": after})

    fields = iter(git(*common, "--numstat", "-z", old, new)
                  .decode(errors="surrogateescape").split("\0")[:-1])
    stats = {}
    for field in fields:
        added, deleted, path = field.split("\t", 2)
        key = (path,) if path else (next(fields), next(fields))
        stats[key] = tuple(None if value == "-" else int(value) for value in (added, deleted))
    for row in rows:
        before, after = row["before"], row["after"]
        key = (before, after) if row["status"].startswith("R") else (after or before,)
        row["added"], row["deleted"] = stats.pop(key)
        row["layer"] = layer(after or before)
    if stats:
        raise ValueError("Git path and line statistics disagree")
    return rows


def layer(path):
    if path.startswith("server/migrations/"):
        return "migration"
    if (re.search(r"[._-](?:test|spec)(?:[./_-]|$)", path)
            or set(path.split("/")) & {"__tests__", "testdata", "test-fixtures", "e2e"}):
        return "test"
    if (path.startswith("server/pkg/db/generated/")
            or Path(path).name in {"pnpm-lock.yaml", "go.sum"}):
        return "generated"
    if path.endswith((".md", ".mdx")) or "/locales/" in path:
        return "docs_locale"
    if path.startswith(".github/") or path.endswith((".yaml", ".yml", ".toml", ".json")):
        return "config"
    return "handwritten"


def summarize(rows):
    by_layer = defaultdict(lambda: {"changes": 0, "added": 0, "deleted": 0, "binary": 0})
    for row in rows:
        counts = by_layer[row["layer"]]
        counts["changes"] += 1
        if row["added"] is None:
            counts["binary"] += 1
        else:
            counts["added"] += row["added"]
            counts["deleted"] += row["deleted"]
    return {"changes": len(rows), "by_layer": dict(by_layer)}


def migration_tree(revision):
    result = {}
    for record in git("ls-tree", "-rz", revision, "--", "server/migrations/").split(b"\0")[:-1]:
        header, path = record.decode().split("\t", 1)
        match = MIGRATION.fullmatch(path)
        if not match:
            continue
        _, logical_name = match.groups()
        if logical_name in result:
            raise ValueError(f"{revision}: duplicate logical migration {logical_name}")
        result[logical_name] = (path, header.split()[2])
    return result


def migration_changes(old, new):
    before, after = migration_tree(old), migration_tree(new)
    entries = []
    for name in sorted(before.keys() | after.keys()):
        old_path, old_blob = before.get(name, (None, None))
        new_path, new_blob = after.get(name, (None, None))
        if (old_path, old_blob) == (new_path, new_blob):
            continue
        if not old_path:
            change = "added"
        elif not new_path:
            change = "removed"
        elif old_path != new_path:
            change = "renumbered" if old_blob == new_blob else "renumbered_with_edits"
        else:
            change = "edited"
        entries.append({"name": name, "before": old_path, "after": new_path,
                        "change": change, "identical_bytes": old_blob == new_blob})
    return entries


def read_groups(fork):
    manifest = json.loads(git("show", f"{fork}:selfhost/patches.json"))
    groups = json.loads(git("show", f"{fork}:selfhost/review-paths.json"))
    if manifest.get("schema_version") != 1 or not manifest.get("patches"):
        raise ValueError("unsupported or empty selfhost patch manifest")
    if not isinstance(groups, dict) or not groups:
        raise ValueError("expected a nonempty review path map")
    patch_ids = {patch["id"] for patch in manifest["patches"]}
    supplemental = {
        "selfhost-integrity-and-build",
        "migration-compatibility",
        "formatting",
        "sqlc-output",
        "localization",
    }
    by_path = defaultdict(list)
    for group, paths in groups.items():
        if group not in patch_ids | supplemental:
            raise ValueError(f"unknown review group: {group}")
        if not isinstance(paths, list) or not paths or any(
            not isinstance(path, str) or not path or path.startswith("/") or ".." in path.split("/")
            for path in paths
        ) or len(paths) != len(set(paths)):
            raise ValueError(f"expected unique literal repository paths for {group}")
        for path in paths:
            by_path[path].append(group)
    return by_path


def fork_mapping(rows, migrations, groups):
    mechanical = {"before": set(), "after": set()}
    for entry in migrations:
        if entry["change"] == "renumbered":
            for side in mechanical:
                mechanical[side].add(entry[side])

    missing = set()
    for row in rows:
        row["groups_by_side"] = {}
        for side, migrations_at_side in mechanical.items():
            path = row[side]
            if path is None:
                continue
            owners = list(groups.get(path, ()))
            if path in migrations_at_side and "migration-compatibility" not in owners:
                owners.append("migration-compatibility")
            if not owners:
                missing.add(path)
            row["groups_by_side"][side] = sorted(owners)
    if missing:
        raise ValueError("unregistered fork paths:\n- " + "\n- ".join(sorted(missing)))


def build(upstream, fork, running):
    upstream, fork, running = map(commit, (upstream, fork, running))
    bases = git("merge-base", "--all", upstream, fork).decode().splitlines()
    if len(bases) != 1:
        raise ValueError("upstream and fork must have one merge base")
    base = bases[0]
    git("merge-base", "--is-ancestor", running, fork)
    retained = paths_and_lines(base, fork)
    fork_migrations = migration_changes(base, fork)
    fork_mapping(retained, fork_migrations, read_groups(fork))
    net = retained if base == upstream else paths_and_lines(upstream, fork)
    run_delta = paths_and_lines(running, fork)
    return {
        "schema_version": 1,
        "commits": {"upstream": upstream, "fork": fork, "running": running, "base": base},
        "upstream_to_fork": {"summary": summarize(net), "paths": net},
        "base_to_fork": {"summary": summarize(retained), "paths": retained},
        "running_to_fork": {"summary": summarize(run_delta), "paths": run_delta},
        "fork_migrations": fork_migrations,
        "fork_migration_counts": {
            change: sum(entry["change"] == change for entry in fork_migrations)
            for change in sorted({entry["change"] for entry in fork_migrations})
        },
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--upstream", required=True)
    parser.add_argument("--fork", required=True)
    parser.add_argument("--current", required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--verify", action="store_true")
    args = parser.parse_args()
    try:
        ledger = build(args.upstream, args.fork, args.current)
        if not args.verify:
            with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8",
                                             dir=args.output.parent, delete=False) as stream:
                temporary = Path(stream.name)
                try:
                    json.dump(ledger, stream, indent=2, sort_keys=True)
                    stream.write("\n")
                    stream.close()
                    os.replace(temporary, args.output)
                finally:
                    temporary.unlink(missing_ok=True)
        if json.loads(args.output.read_text(encoding="utf-8")) != ledger:
            raise ValueError("review ledger does not match the selected commits and coverage map")
    except (KeyError, TypeError, OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"selfhost coverage FAILED: {error}", file=sys.stderr)
        return 1
    print(f"selfhost coverage PASS: {args.fork}; {args.output}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
