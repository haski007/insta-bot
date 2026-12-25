#!/usr/bin/env python
"""Median [min..max] over <dir>/sim_run_N.txt and <dir>/sim_base_run_N.txt -> <dir>/sim_summary.txt

  python tests_instloader/sim_summary.py <dir with the reports of sim_cycles.py --out-dir>
"""
import ast
import glob
import os
import statistics
import sys

RESULTS = sys.argv[1]


def load(path):
    d = {}
    for line in open(path):
        k, _, v = line.rstrip("\n").partition(" = ")
        try:
            d[k] = ast.literal_eval(v)
        except (ValueError, SyntaxError):
            d[k] = v
    return d


out = []
for tag, label in (("sim_run_", "this checkout"), ("sim_base_run_", "base (--label base_)")):
    runs = [load(p) for p in sorted(glob.glob(os.path.join(RESULTS, f"{tag}[0-9]*.txt")))]
    if not runs:
        continue
    out.append(f"== {label}: {len(runs)} runs, median [min..max] ==")

    def stat(name, pick):
        vals = [pick(r) for r in runs]
        out.append(f"{name} = {statistics.median(vals)} [{min(vals)}..{max(vals)}]")

    for k in ("ok_ms_p50", "ok_ms_p95", "ok_ms_max", "cold_first_request_ms", "wall_s", "settle_s",
              "requests_total", "retries", "requests_per_success", "jobs_succeeded",
              "peak_workdirs_between_jobs", "server_log_tracebacks", "server_log_netguard_blocks"):
        stat(k, lambda r, k=k: r[k])
    for snap in ("before", "after"):
        for k in ("workdirs", "bytes", "fds", "threads", "rss_kb"):
            stat(f"{snap}.{k}", lambda r, s=snap, k=k: r[s][k])
    for snap in ("after_sigkill", "after_restart"):
        for k in ("workdirs", "bytes"):
            stat(f"{snap}.{k}", lambda r, s=snap, k=k: r[s][k])
    out.append("")

with open(os.path.join(RESULTS, "sim_summary.txt"), "w") as f:
    f.write("\n".join(out))
print("\n".join(out))
