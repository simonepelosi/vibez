#!/usr/bin/env python3
"""Format `benchstat -format csv` output into a readable GitHub PR comment."""

from __future__ import annotations

import argparse
import csv
import math
import re
import sys
from dataclasses import dataclass, field
from pathlib import Path

MARKER = "<!-- vibez-benchmark-summary -->"
MAX_COMMENT_CHARS = 60_000
GOMAXPROCS_RE = re.compile(r"-\d+$")
PCT_RE = re.compile(r"^([+-]?\d+(?:\.\d+)?)%$")

UNIT_TIME = "sec/op"
UNIT_MEM = "B/op"
UNIT_ALLOCS = "allocs/op"


@dataclass
class Metric:
    before: float | None = None
    after: float | None = None
    before_ci: str = ""
    after_ci: str = ""
    delta: str = ""
    p: str = ""


@dataclass
class BenchmarkRow:
    pkg: str
    name: str
    metrics: dict[str, Metric] = field(default_factory=dict)


def parse_float(raw: str) -> float | None:
    s = raw.strip()
    if not s:
        return None
    try:
        v = float(s)
    except ValueError:
        return None
    if math.isnan(v) or math.isinf(v):
        return None
    return v


def parse_pct(delta: str) -> float | None:
    m = PCT_RE.match(delta.strip())
    if not m:
        return None
    return float(m.group(1))


def short_pkg(pkg: str, module_prefix: str) -> str:
    if module_prefix and pkg.startswith(module_prefix):
        trimmed = pkg[len(module_prefix) :]
        return trimmed or "."
    return pkg or "."


def short_bench(name: str) -> str:
    return GOMAXPROCS_RE.sub("", name.strip())


def parse_benchstat_csv(
    csv_text: str, module_prefix: str = "github.com/simone-vibes/vibez/"
) -> tuple[list[BenchmarkRow], str]:
    """Parse `benchstat -format csv` into ordered BenchmarkRow entries + CPU info."""
    rows_by_key: dict[tuple[str, str], BenchmarkRow] = {}
    ordered_keys: list[tuple[str, str]] = []

    current_pkg = ""
    cpu_info = ""

    before_col: int | None = None
    after_col: int | None = None
    delta_col: int | None = None
    p_col: int | None = None
    current_unit: str | None = None
    expect_unit_header = False

    reader = csv.reader(csv_text.splitlines())
    for raw_row in reader:
        if not raw_row or all(cell.strip() == "" for cell in raw_row):
            before_col = after_col = delta_col = p_col = None
            current_unit = None
            expect_unit_header = False
            continue

        if len(raw_row) == 1:
            cell = raw_row[0].strip()
            if cell.startswith("pkg:"):
                current_pkg = short_pkg(cell[4:].strip(), module_prefix)
            elif cell.startswith("cpu:") and not cpu_info:
                cpu_info = cell[4:].strip()
            before_col = after_col = delta_col = p_col = None
            current_unit = None
            expect_unit_header = False
            continue

        if expect_unit_header:
            expect_unit_header = False
            unit_idx = before_col if before_col is not None else after_col
            current_unit = (
                raw_row[unit_idx].strip()
                if unit_idx is not None and unit_idx < len(raw_row)
                else ""
            )
            delta_col = None
            p_col = None
            for idx, col_name in enumerate(raw_row):
                c = col_name.strip()
                if c == "vs base":
                    delta_col = idx
                elif c == "P":
                    p_col = idx
            continue

        if raw_row[0].strip() == "":
            found_before = None
            found_after = None
            for idx, col_name in enumerate(raw_row[1:], start=1):
                c = col_name.strip()
                if c == "before":
                    found_before = idx
                elif c == "after":
                    found_after = idx
            if found_before is not None or found_after is not None:
                before_col = found_before
                after_col = found_after
                expect_unit_header = True
                current_unit = None
                continue

        if not current_unit:
            continue

        label = raw_row[0].strip()
        if not label or label == "geomean":
            continue

        bench_name = short_bench(label)
        key = (current_pkg or ".", bench_name)
        entry = rows_by_key.get(key)
        if entry is None:
            entry = BenchmarkRow(pkg=key[0], name=key[1])
            rows_by_key[key] = entry
            ordered_keys.append(key)

        def cell_at(idx: int | None) -> str:
            if idx is None or idx >= len(raw_row):
                return ""
            return raw_row[idx].strip()

        metric = Metric(
            before=parse_float(cell_at(before_col)),
            after=parse_float(cell_at(after_col)),
            before_ci=cell_at(before_col + 1 if before_col is not None else None),
            after_ci=cell_at(after_col + 1 if after_col is not None else None),
            delta=cell_at(delta_col),
            p=cell_at(p_col),
        )
        entry.metrics[current_unit] = metric

    return [rows_by_key[k] for k in ordered_keys], cpu_info


def _fmt_sig(v: float) -> str:
    if v == 0:
        return "0"
    av = abs(v)
    if av >= 100:
        return f"{v:.0f}"
    if av >= 10:
        return f"{v:.1f}"
    return f"{v:.2f}"


def fmt_time(sec: float) -> str:
    if sec == 0:
        return "0ns"
    av = abs(sec)
    if av < 1e-6:
        return f"{_fmt_sig(sec * 1e9)}ns"
    if av < 1e-3:
        return f"{_fmt_sig(sec * 1e6)}µs"
    if av < 1.0:
        return f"{_fmt_sig(sec * 1e3)}ms"
    return f"{_fmt_sig(sec)}s"


def fmt_bytes(val: float) -> str:
    if val == 0:
        return "0 B"
    av = abs(val)
    if av < 1024:
        if abs(val - round(val)) < 1e-6:
            return f"{int(round(val))} B"
        return f"{_fmt_sig(val)} B"
    if av < 1024**2:
        return f"{_fmt_sig(val / 1024)} KiB"
    if av < 1024**3:
        return f"{_fmt_sig(val / 1024**2)} MiB"
    return f"{_fmt_sig(val / 1024**3)} GiB"


def fmt_allocs(val: float) -> str:
    if val == 0:
        return "0"
    av = abs(val)
    if av < 1000:
        if abs(val - round(val)) < 1e-6:
            return str(int(round(val)))
        return _fmt_sig(val)
    if av < 1_000_000:
        return f"{_fmt_sig(val / 1000)}k"
    return f"{_fmt_sig(val / 1_000_000)}M"


def threshold_for(unit: str, time_threshold: float, mem_threshold: float) -> float:
    if unit == UNIT_TIME:
        return time_threshold
    if unit == UNIT_MEM:
        return mem_threshold
    if unit == UNIT_ALLOCS:
        return 0.0
    return time_threshold


def metric_direction(
    metric: Metric | None, unit: str, time_threshold: float, mem_threshold: float
) -> str:
    """Return 'slower', 'faster', 'added', 'removed', or 'unchanged'."""
    if metric is None:
        return "unchanged"
    if metric.before is None and metric.after is not None:
        return "added"
    if metric.before is not None and metric.after is None:
        return "removed"
    pct = parse_pct(metric.delta)
    if pct is None:
        return "unchanged"
    thresh = threshold_for(unit, time_threshold, mem_threshold)
    if thresh == 0.0:
        if abs(pct) == 0.0:
            return "unchanged"
    elif abs(pct) < thresh:
        return "unchanged"
    return "faster" if pct < 0 else "slower"


def classify_row(
    row: BenchmarkRow, time_threshold: float, mem_threshold: float
) -> str:
    """Classify a benchmark row as added, removed, slower, faster, or unchanged."""
    dirs = [
        metric_direction(row.metrics.get(u), u, time_threshold, mem_threshold)
        for u in (UNIT_TIME, UNIT_MEM, UNIT_ALLOCS)
        if u in row.metrics
    ]
    if dirs and all(d == "added" for d in dirs):
        return "added"
    if dirs and all(d == "removed" for d in dirs):
        return "removed"
    if "slower" in dirs:
        return "slower"
    if "faster" in dirs:
        return "faster"
    return "unchanged"


def fmt_metric_cells(
    metric: Metric | None,
    unit: str,
    fmt_fn,
    time_threshold: float,
    mem_threshold: float,
) -> tuple[str, str]:
    if metric is None:
        return "—", "—"
    if metric.before is None and metric.after is not None:
        return f"`{fmt_fn(metric.after)}`", "🆕"
    if metric.before is not None and metric.after is None:
        return f"`{fmt_fn(metric.before)}`", "🗑️"
    assert metric.before is not None and metric.after is not None

    b_str = fmt_fn(metric.before)
    a_str = fmt_fn(metric.after)
    val_cell = f"`{b_str}`" if b_str == a_str else f"`{b_str} → {a_str}`"

    delta_raw = metric.delta.strip()
    if not delta_raw or delta_raw == "~":
        return val_cell, "`~`"
    if delta_raw == "?":
        return val_cell, "`?`"

    pct = parse_pct(delta_raw)
    if pct is None:
        return val_cell, f"`{delta_raw}`"

    direction = metric_direction(metric, unit, time_threshold, mem_threshold)
    if direction == "faster":
        return val_cell, f"🟢 **{pct:+.1f}%**"
    if direction == "slower":
        return val_cell, f"🔴 **{pct:+.1f}%**"
    return val_cell, f"`{pct:+.1f}%`"


def esc_md(text: str) -> str:
    return text.replace("|", "\\|")


def render_table_row(
    row: BenchmarkRow,
    include_pkg: bool,
    time_threshold: float,
    mem_threshold: float,
) -> str:
    t_val, t_delta = fmt_metric_cells(
        row.metrics.get(UNIT_TIME), UNIT_TIME, fmt_time, time_threshold, mem_threshold
    )
    m_val, m_delta = fmt_metric_cells(
        row.metrics.get(UNIT_MEM), UNIT_MEM, fmt_bytes, time_threshold, mem_threshold
    )
    a_val, a_delta = fmt_metric_cells(
        row.metrics.get(UNIT_ALLOCS),
        UNIT_ALLOCS,
        fmt_allocs,
        time_threshold,
        mem_threshold,
    )
    cols = []
    if include_pkg:
        cols.append(f"`{esc_md(row.pkg)}`")
    cols.extend(
        [f"`{esc_md(row.name)}`", t_val, t_delta, m_val, m_delta, a_val, a_delta]
    )
    return "| " + " | ".join(cols) + " |"


def _plural(n: int, singular: str, plural: str | None = None) -> str:
    word = singular if n == 1 else (plural or singular + "s")
    return f"{n} {word}"


def format_comment(
    csv_text: str,
    raw_text: str = "",
    *,
    base_ref: str = "main",
    base_sha: str = "",
    head_sha: str = "",
    meta: str = "`ubuntu-latest` · `-benchtime=50ms -count=6`",
    module_prefix: str = "github.com/simone-vibes/vibez/",
    time_threshold: float = 5.0,
    mem_threshold: float = 1.0,
) -> str:
    rows, cpu_info = parse_benchstat_csv(csv_text, module_prefix=module_prefix)

    pkgs_ordered: list[str] = []
    by_pkg: dict[str, list[BenchmarkRow]] = {}
    for row in rows:
        if row.pkg not in by_pkg:
            pkgs_ordered.append(row.pkg)
            by_pkg[row.pkg] = []
        by_pkg[row.pkg].append(row)

    notable: list[BenchmarkRow] = []
    counts = {"faster": 0, "slower": 0, "added": 0, "removed": 0, "unchanged": 0}
    for row in rows:
        cls = classify_row(row, time_threshold, mem_threshold)
        counts[cls] += 1
        if cls != "unchanged":
            notable.append(row)

    lines: list[str] = [
        MARKER,
        "## ⚡ Go Benchmarks",
        "",
    ]

    ref_parts = []
    if base_sha and head_sha:
        ref_parts.append(f"`{base_ref}` (`{base_sha[:7]}`) → PR (`{head_sha[:7]}`)")
    if meta:
        ref_parts.append(meta)
    if cpu_info:
        ref_parts.append(f"`{cpu_info}`")
    if ref_parts:
        lines.append(" · ".join(ref_parts))
        lines.append("")

    threshold_note = (
        f"notable: `p < 0.05`, `|Δ time| ≥ {time_threshold:g}%`, "
        f"`|Δ mem| ≥ {mem_threshold:g}%`, or alloc change"
    )

    if not rows:
        lines.append("> ℹ️ No benchmark comparison data produced.")
    elif not notable:
        lines.append(
            f"> ✅ **No notable changes** across **{_plural(len(rows), 'benchmark')}** "
            f"({_plural(len(pkgs_ordered), 'package')}) — all within noise (*{threshold_note}*)."
        )
    else:
        summary_bits = [
            f"🟢 **{counts['faster']} faster**",
            f"🔴 **{counts['slower']} slower**",
        ]
        if counts["added"]:
            summary_bits.append(f"🆕 **{counts['added']} new**")
        if counts["removed"]:
            summary_bits.append(f"🗑️ **{counts['removed']} removed**")
        summary_bits.append(f"⚪ **{counts['unchanged']} unchanged**")
        lines.append(
            "> **Summary:** " + " · ".join(summary_bits) + f" *({threshold_note})*"
        )
        lines.append("")
        lines.append("### Notable changes")
        lines.append("")
        lines.append(
            "| Package | Benchmark | Time | Δ Time | Memory | Δ Mem | Allocs | Δ Allocs |"
        )
        lines.append("| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |")
        for row in notable:
            lines.append(
                render_table_row(
                    row,
                    include_pkg=True,
                    time_threshold=time_threshold,
                    mem_threshold=mem_threshold,
                )
            )

    if rows:
        lines.append("")
        lines.append("<details>")
        lines.append(
            f"<summary>📊 Full results ({_plural(len(rows), 'benchmark')} across "
            f"{_plural(len(pkgs_ordered), 'package')})</summary>"
        )
        lines.append("")
        for pkg in pkgs_ordered:
            lines.append(f"#### `{esc_md(pkg)}`")
            lines.append("")
            lines.append(
                "| Benchmark | Time | Δ Time | Memory | Δ Mem | Allocs | Δ Allocs |"
            )
            lines.append("| --- | ---: | ---: | ---: | ---: | ---: | ---: |")
            for row in by_pkg[pkg]:
                lines.append(
                    render_table_row(
                        row,
                        include_pkg=False,
                        time_threshold=time_threshold,
                        mem_threshold=mem_threshold,
                    )
                )
            lines.append("")
        lines.append("</details>")

    body_without_raw = "\n".join(lines).rstrip() + "\n"

    raw_clean = raw_text.strip()
    if raw_clean:
        raw_section = (
            "\n<details>\n"
            "<summary>Raw <code>benchstat</code> output</summary>\n\n"
            "```text\n"
            f"{raw_clean}\n"
            "```\n\n"
            "</details>\n"
        )
        if len(body_without_raw) + len(raw_section) <= MAX_COMMENT_CHARS:
            return body_without_raw + raw_section
        budget = MAX_COMMENT_CHARS - len(body_without_raw) - 200
        if budget > 500:
            truncated = raw_clean[:budget].rstrip() + "\n... (truncated)"
            return (
                body_without_raw
                + "\n<details>\n"
                + "<summary>Raw <code>benchstat</code> output (truncated)</summary>\n\n"
                + "```text\n"
                + f"{truncated}\n"
                + "```\n\n"
                + "</details>\n"
            )

    return body_without_raw


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--csv", required=True, help="Path to benchstat CSV file")
    parser.add_argument("--raw", default="", help="Optional path to raw benchstat text")
    parser.add_argument("--base-ref", default="main")
    parser.add_argument("--base-sha", default="")
    parser.add_argument("--head-sha", default="")
    parser.add_argument(
        "--meta", default="`ubuntu-latest` · `-benchtime=50ms -count=6`"
    )
    parser.add_argument("--module-prefix", default="github.com/simone-vibes/vibez/")
    parser.add_argument("--time-threshold", type=float, default=5.0)
    parser.add_argument("--mem-threshold", type=float, default=1.0)
    parser.add_argument("--output", default="", help="Output markdown path (default: stdout)")
    args = parser.parse_args(argv)

    csv_text = Path(args.csv).read_text(encoding="utf-8")
    raw_text = Path(args.raw).read_text(encoding="utf-8") if args.raw else ""

    comment = format_comment(
        csv_text,
        raw_text,
        base_ref=args.base_ref,
        base_sha=args.base_sha,
        head_sha=args.head_sha,
        meta=args.meta,
        module_prefix=args.module_prefix,
        time_threshold=args.time_threshold,
        mem_threshold=args.mem_threshold,
    )

    if args.output:
        Path(args.output).write_text(comment, encoding="utf-8")
    else:
        sys.stdout.write(comment)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
