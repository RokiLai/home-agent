#!/usr/bin/env python3
"""Verify that a push to the release branch originated from a merged dev PR."""

from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys
import time
from typing import Any, Callable

_COMMIT_SHA_RE = re.compile(r"^[0-9a-fA-F]{40}$")
_ZERO_SHA = "0" * 40


def is_valid_commit_sha(value: str) -> bool:
    """Return True if value is a non-zero 40-character hexadecimal commit SHA."""
    if not isinstance(value, str):
        return False
    return bool(_COMMIT_SHA_RE.match(value)) and value != _ZERO_SHA


def is_matching_dev_merge_pr(
    pr: Any,
    repo: str,
    sha: str,
    base_branch: str = "main",
    head_branch: str = "dev",
) -> bool:
    """Return True if pr describes a merged same-repo head->base PR producing sha."""
    if not isinstance(pr, dict):
        return False
    if not pr.get("merged_at"):
        return False
    base = pr.get("base") or {}
    head = pr.get("head") or {}
    head_repo = head.get("repo") or {}
    if base.get("ref") != base_branch:
        return False
    if head.get("ref") != head_branch:
        return False
    head_full_name = head_repo.get("full_name") or ""
    if not isinstance(head_full_name, str) or head_full_name.lower() != repo.lower():
        return False
    return pr.get("merge_commit_sha") == sha


def gh_api_json(endpoint: str) -> Any:
    """Fetch and parse JSON from a GitHub REST API endpoint using gh CLI."""
    proc = subprocess.run(
        ["gh", "api", endpoint],
        capture_output=True,
        text=True,
        check=False,
    )
    if proc.returncode != 0:
        detail = (proc.stderr or proc.stdout).strip() or f"exit status {proc.returncode}"
        raise RuntimeError(f"gh api {endpoint} failed: {detail}")
    try:
        return json.loads(proc.stdout)
    except json.JSONDecodeError as exc:
        raise RuntimeError(f"gh api {endpoint} returned invalid JSON: {exc}") from exc


def _find_matching_pr(
    items: Any,
    repo: str,
    sha: str,
    base_branch: str,
    head_branch: str,
) -> dict[str, Any] | None:
    if not isinstance(items, list):
        raise RuntimeError(f"unexpected GitHub API response type: {type(items).__name__}")
    for pr in items:
        if is_matching_dev_merge_pr(pr, repo, sha, base_branch, head_branch):
            return pr
    return None


def verify_dev_merge(
    repo: str,
    sha: str,
    before: str,
    base_branch: str = "main",
    head_branch: str = "dev",
    attempts: int = 5,
    delay: float = 2.0,
    fetch_json: Callable[[str], Any] | None = None,
    sleep_fn: Callable[[float], None] | None = None,
) -> bool:
    """Verify via GitHub REST API that sha came from a merged same-repo dev->main PR."""
    if fetch_json is None:
        fetch_json = gh_api_json
    if sleep_fn is None:
        sleep_fn = time.sleep
    if not is_valid_commit_sha(sha):
        print(f"Skipping release: invalid head commit SHA {sha!r}", file=sys.stderr)
        return False
    if not is_valid_commit_sha(before):
        print(f"Skipping release: invalid base commit SHA {before!r}", file=sys.stderr)
        return False

    pulls_endpoint = (
        f"repos/{repo}/pulls?state=closed&base={base_branch}"
        "&sort=updated&direction=desc&per_page=20"
    )
    commit_pulls_endpoint = f"repos/{repo}/commits/{sha}/pulls"

    total_attempts = max(1, attempts)
    for attempt in range(1, total_attempts + 1):
        for endpoint in (pulls_endpoint, commit_pulls_endpoint):
            matched = _find_matching_pr(
                fetch_json(endpoint),
                repo,
                sha,
                base_branch,
                head_branch,
            )
            if matched is not None:
                pr_number = matched.get("number")
                print(
                    f"Authorized release: commit {sha} matched merged PR #{pr_number} "
                    f"({head_branch} -> {base_branch})",
                    file=sys.stderr,
                )
                return True
        if attempt < total_attempts:
            sleep_fn(delay)

    print(
        f"Skipping release: no merged PR ({head_branch} -> {base_branch}) found for {sha}",
        file=sys.stderr,
    )
    return False


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, help="Repository in owner/name format")
    parser.add_argument("--sha", required=True, help="Pushed head commit SHA")
    parser.add_argument("--before", required=True, help="Push before commit SHA")
    parser.add_argument("--base-branch", default="main", help="Target base branch (default: main)")
    parser.add_argument("--head-branch", default="dev", help="Allowed source branch (default: dev)")
    parser.add_argument("--attempts", type=int, default=5, help="Max API polling attempts (default: 5)")
    parser.add_argument("--delay", type=float, default=2.0, help="Delay seconds between attempts (default: 2.0)")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        authorized = verify_dev_merge(
            repo=args.repo,
            sha=args.sha,
            before=args.before,
            base_branch=args.base_branch,
            head_branch=args.head_branch,
            attempts=args.attempts,
            delay=args.delay,
        )
    except Exception as exc:
        print(f"Error verifying release trigger: {exc}", file=sys.stderr)
        return 1
    print("true" if authorized else "false")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
