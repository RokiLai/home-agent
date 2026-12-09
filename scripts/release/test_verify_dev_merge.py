#!/usr/bin/env python3
"""Unit tests for scripts/release/verify_dev_merge.py."""

from __future__ import annotations

import contextlib
import io
import sys
import unittest
from pathlib import Path
from unittest import mock

_MODULE_DIR = str(Path(__file__).resolve().parent)
if _MODULE_DIR not in sys.path:
    sys.path.insert(0, _MODULE_DIR)

import verify_dev_merge as vdm  # noqa: E402

_REPO = "RokiLai/home-agent"
_HEAD_SHA = "36fc38bbf507272828d2e68a6075e3248b5257f2"
_BEFORE_SHA = "407bf7ec81c1a12da2545842cdd6d634913603c8"


def _make_pr(
    *,
    number: int = 92,
    merged_at: str | None = "2026-12-09T03:49:52Z",
    base_ref: str = "main",
    head_ref: str = "dev",
    head_repo: str | None = _REPO,
    merge_commit_sha: str = _HEAD_SHA,
) -> dict:
    return {
        "number": number,
        "merged_at": merged_at,
        "base": {"ref": base_ref},
        "head": {
            "ref": head_ref,
            "repo": None if head_repo is None else {"full_name": head_repo},
        },
        "merge_commit_sha": merge_commit_sha,
    }


class VerifyDevMergeTest(unittest.TestCase):
    def test_matching_merged_dev_pr_on_first_attempt(self) -> None:
        calls: list[str] = []
        sleeps: list[float] = []

        def fake_fetch(endpoint: str) -> list[dict]:
            calls.append(endpoint)
            if "/pulls?" in endpoint:
                return [_make_pr()]
            raise AssertionError(f"fallback endpoint should not be called: {endpoint}")

        self.assertTrue(
            vdm.verify_dev_merge(
                _REPO,
                _HEAD_SHA,
                _BEFORE_SHA,
                attempts=3,
                delay=1.5,
                fetch_json=fake_fetch,
                sleep_fn=sleeps.append,
            )
        )
        self.assertEqual(len(calls), 1)
        self.assertIn("pulls?state=closed&base=main", calls[0])
        self.assertEqual(sleeps, [])

    def test_eventual_consistency_uses_fallback_after_retry(self) -> None:
        calls: list[str] = []
        sleeps: list[float] = []

        def fake_fetch(endpoint: str) -> list[dict]:
            calls.append(endpoint)
            if len(calls) <= 2:
                return []
            if endpoint.endswith(f"/commits/{_HEAD_SHA}/pulls"):
                return [_make_pr()]
            return []

        self.assertTrue(
            vdm.verify_dev_merge(
                _REPO,
                _HEAD_SHA,
                _BEFORE_SHA,
                attempts=3,
                delay=2.0,
                fetch_json=fake_fetch,
                sleep_fn=sleeps.append,
            )
        )
        self.assertEqual(sleeps, [2.0])
        self.assertEqual(len(calls), 4)
        self.assertTrue(calls[-1].endswith(f"/commits/{_HEAD_SHA}/pulls"))

    def test_direct_push_with_empty_results_returns_false(self) -> None:
        calls: list[str] = []
        sleeps: list[float] = []

        def fake_fetch(endpoint: str) -> list[dict]:
            calls.append(endpoint)
            return []

        self.assertFalse(
            vdm.verify_dev_merge(
                _REPO,
                _HEAD_SHA,
                _BEFORE_SHA,
                attempts=3,
                delay=0.5,
                fetch_json=fake_fetch,
                sleep_fn=sleeps.append,
            )
        )
        self.assertEqual(len(calls), 6)
        self.assertEqual(sleeps, [0.5, 0.5])

    def test_rejects_closed_unmerged_pr(self) -> None:
        self.assertFalse(
            vdm.verify_dev_merge(
                _REPO,
                _HEAD_SHA,
                _BEFORE_SHA,
                attempts=1,
                fetch_json=lambda _: [_make_pr(merged_at=None)],
                sleep_fn=lambda _: None,
            )
        )

    def test_rejects_merged_pr_from_non_dev_branch(self) -> None:
        self.assertFalse(
            vdm.verify_dev_merge(
                _REPO,
                _HEAD_SHA,
                _BEFORE_SHA,
                attempts=1,
                fetch_json=lambda _: [_make_pr(head_ref="hotfix")],
                sleep_fn=lambda _: None,
            )
        )

    def test_rejects_merged_pr_from_fork_repo(self) -> None:
        self.assertFalse(
            vdm.verify_dev_merge(
                _REPO,
                _HEAD_SHA,
                _BEFORE_SHA,
                attempts=1,
                fetch_json=lambda _: [_make_pr(head_repo="attacker/home-agent")],
                sleep_fn=lambda _: None,
            )
        )

    def test_rejects_mismatched_merge_commit_sha(self) -> None:
        self.assertFalse(
            vdm.verify_dev_merge(
                _REPO,
                _HEAD_SHA,
                _BEFORE_SHA,
                attempts=1,
                fetch_json=lambda _: [_make_pr(merge_commit_sha="f" * 40)],
                sleep_fn=lambda _: None,
            )
        )

    def test_rejects_zero_or_empty_before_sha_without_calling_api(self) -> None:
        for invalid_before in ("0" * 40, "", "not-a-sha"):
            with self.subTest(before=invalid_before):
                called = False

                def fail_if_called(_: str) -> list[dict]:
                    nonlocal called
                    called = True
                    return []

                self.assertFalse(
                    vdm.verify_dev_merge(
                        _REPO,
                        _HEAD_SHA,
                        invalid_before,
                        attempts=1,
                        fetch_json=fail_if_called,
                        sleep_fn=lambda _: None,
                    )
                )
                self.assertFalse(called)

    def test_api_error_fails_closed(self) -> None:
        def failing_fetch(_: str) -> list[dict]:
            raise RuntimeError("gh api rate limit exceeded")

        with self.assertRaises(RuntimeError):
            vdm.verify_dev_merge(
                _REPO,
                _HEAD_SHA,
                _BEFORE_SHA,
                attempts=1,
                fetch_json=failing_fetch,
                sleep_fn=lambda _: None,
            )

        stdout = io.StringIO()
        stderr = io.StringIO()
        with (
            mock.patch.object(vdm, "gh_api_json", side_effect=RuntimeError("HTTP 500")),
            contextlib.redirect_stdout(stdout),
            contextlib.redirect_stderr(stderr),
        ):
            rc = vdm.main(["--repo", _REPO, "--sha", _HEAD_SHA, "--before", _BEFORE_SHA, "--attempts", "1"])

        self.assertEqual(rc, 1)
        self.assertEqual(stdout.getvalue(), "")
        self.assertIn("HTTP 500", stderr.getvalue())

    def test_main_prints_true_or_false_on_success(self) -> None:
        for payload, expected in (([_make_pr()], "true\n"), ([], "false\n")):
            with self.subTest(expected=expected.strip()):
                stdout = io.StringIO()
                stderr = io.StringIO()
                with (
                    mock.patch.object(vdm, "gh_api_json", return_value=payload),
                    contextlib.redirect_stdout(stdout),
                    contextlib.redirect_stderr(stderr),
                ):
                    rc = vdm.main(
                        ["--repo", _REPO, "--sha", _HEAD_SHA, "--before", _BEFORE_SHA, "--attempts", "1", "--delay", "0"]
                    )
                self.assertEqual(rc, 0)
                self.assertEqual(stdout.getvalue(), expected)


if __name__ == "__main__":
    unittest.main()
