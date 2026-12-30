#!/usr/bin/env python3
"""Unit tests for .github/scripts/format_benchstat.py."""

from __future__ import annotations

import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import format_benchstat as fb  # noqa: E402


SAMPLE_NO_CHANGE_CSV = """\
goos: linux
goarch: amd64
pkg: github.com/simone-vibes/vibez/internal/tui
cpu: AMD EPYC 9V74 80-Core Processor
,before,,after,,,
,sec/op,CI,sec/op,CI,vs base,P
ModelView-4,1.579e-05,2%,1.575e-05,2%,~,p=0.589 n=6
RenderProgressBar-4,4.733e-06,2%,4.631e-06,2%,-2.16%,p=0.004 n=6
geomean,8.64e-06,,8.54e-06,,-1.16%,

,before,,after,,,
,B/op,CI,B/op,CI,vs base,P
ModelView-4,12308,0%,12308,0%,~,p=0.506 n=6
RenderProgressBar-4,2192,0%,2192,0%,~,p=1.000 n=6
geomean,5194,,5194,,0.00%,

,before,,after,,,
,allocs/op,CI,allocs/op,CI,vs base,P
ModelView-4,2,0%,2,0%,~,p=1.000 n=6
RenderProgressBar-4,9,0%,9,0%,~,p=1.000 n=6
geomean,4.24,,4.24,,+0.00%,
"""

SAMPLE_CHANGES_CSV = """\
goos: linux
goarch: amd64
pkg: github.com/simone-vibes/vibez/internal/tui
cpu: AMD EPYC 9V74 80-Core Processor
,before,,after,,,
,sec/op,CI,sec/op,CI,vs base,P
ModelView-4,1.5784e-05,4%,9.98e-06,4%,-36.77%,p=0.002 n=6
SlowCase-4,1.0e-06,1%,1.25e-06,1%,+25.00%,p=0.002 n=6
AddedBench-4,,,5.0e-07,1%,,
RemovedBench-4,8.0e-07,1%,,,,,
geomean,3.97e-06,,3.53e-06,,-11.08%,

,before,,after,,,
,B/op,CI,B/op,CI,vs base,P
ModelView-4,12308,0%,12302,0%,-0.05%,p=0.002 n=6
SlowCase-4,1024,0%,2048,0%,+100.00%,p=0.002 n=6
AddedBench-4,,,64,0%,,
RemovedBench-4,32,0%,,,,,

,before,,after,,,
,allocs/op,CI,allocs/op,CI,vs base,P
ModelView-4,2,0%,2,0%,~,p=1.000 n=6
SlowCase-4,1,0%,3,0%,+200.00%,p=0.002 n=6
AddedBench-4,,,1,0%,,
RemovedBench-4,1,0%,,,,,

pkg: github.com/simone-vibes/vibez/internal/newpkg
,after,
,sec/op,CI
BrandNew-4,2.5e-09,1%
"""


class FormatBenchstatTests(unittest.TestCase):
    def test_no_notable_changes_is_compact(self) -> None:
        out = fb.format_comment(
            SAMPLE_NO_CHANGE_CSV,
            raw_text="raw benchstat text",
            base_ref="main",
            base_sha="86e52d5abcdef",
            head_sha="073bc8b123456",
        )
        self.assertIn(fb.MARKER, out)
        self.assertIn("`main` (`86e52d5`) → PR (`073bc8b`)", out)
        self.assertIn("No notable changes", out)
        self.assertNotIn("### Notable changes", out)
        # Small -2.16% time delta stays subtle, not flagged red/green
        self.assertIn("`-2.2%`", out)
        self.assertNotIn("🟢", out)
        self.assertNotIn("🔴", out)
        self.assertIn("Full results (2 benchmarks across 1 package)", out)
        self.assertIn("Raw <code>benchstat</code> output", out)
        self.assertIn("raw benchstat text", out)

    def test_notable_changes_and_added_removed(self) -> None:
        out = fb.format_comment(
            SAMPLE_CHANGES_CSV,
            base_ref="main",
            base_sha="f43ec87",
            head_sha="81cec76",
        )
        self.assertIn("### Notable changes", out)
        self.assertIn("🟢 **1 faster**", out)
        self.assertIn("🔴 **1 slower**", out)
        self.assertIn("🆕 **2 new**", out)
        self.assertIn("🗑️ **1 removed**", out)
        self.assertIn("🟢 **-36.8%**", out)
        self.assertIn("🔴 **+25.0%**", out)
        self.assertIn("🔴 **+100.0%**", out)
        self.assertIn("🔴 **+200.0%**", out)
        # -0.05% memory noise on ModelView is below 1% threshold
        self.assertIn("`-0.1%`", out)
        self.assertIn("`internal/newpkg`", out)
        self.assertIn("`BrandNew`", out)
        self.assertIn("`2.50ns`", out)

    def test_value_formatters(self) -> None:
        self.assertEqual(fb.fmt_time(0), "0ns")
        self.assertEqual(fb.fmt_time(3.01e-9), "3.01ns")
        self.assertEqual(fb.fmt_time(15.784e-6), "15.8µs")
        self.assertEqual(fb.fmt_time(4.071e-3), "4.07ms")
        self.assertEqual(fb.fmt_time(1.5), "1.50s")
        self.assertEqual(fb.fmt_bytes(0), "0 B")
        self.assertEqual(fb.fmt_bytes(80), "80 B")
        self.assertEqual(fb.fmt_bytes(12308), "12.0 KiB")
        self.assertEqual(fb.fmt_bytes(2.087 * 1024**2), "2.09 MiB")
        self.assertEqual(fb.fmt_allocs(0), "0")
        self.assertEqual(fb.fmt_allocs(2), "2")
        self.assertEqual(fb.fmt_allocs(55040), "55.0k")

    def test_empty_input(self) -> None:
        out = fb.format_comment("")
        self.assertIn("No benchmark comparison data produced.", out)

    def test_truncates_oversized_raw_output(self) -> None:
        huge = "x" * 70_000
        out = fb.format_comment(SAMPLE_NO_CHANGE_CSV, raw_text=huge)
        self.assertLessEqual(len(out), fb.MAX_COMMENT_CHARS)
        self.assertIn("... (truncated)", out)


if __name__ == "__main__":
    unittest.main()
