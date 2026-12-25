#!/usr/bin/env python
"""100 small /video cycles with interruptions against a real local uvicorn instance.

  scripts/test_instloader.sh --sim --run 1                       # this checkout
  scripts/test_instloader.sh --sim --run 1 --target <other checkout>/instloader --label base_
  --out-dir <dir> (or BENCH_RESULTS) also saves the report as sim_<label>run_<n>.txt

yt-dlp is stubbed (ydl_stub.py), outbound network is blocked in the server process,
everything is written under a system temp dir and removed afterwards.
Client model: one job = one video; a failed/interrupted first attempt is retried with a
plain request, at most 2 retries.
"""
import argparse
import glob
import hashlib
import http.client
import os
import platform
import random
import shutil
import signal
import socket
import statistics
import struct
import subprocess
import sys
import tempfile
import time
from urllib.parse import quote

import psutil

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)  # repository root: holds the `instloader` package
SMALL = 64 * 1024
BIG = 8 * 1024 * 1024  # sparse; only for mid-body interruptions so the server is really mid-send


def workdirs(tmp):
    return glob.glob(os.path.join(tmp, "ytdlp-*"))


def tree_bytes(tmp):
    total = 0
    for d in workdirs(tmp):
        for base, _d, files in os.walk(d):
            for n in files:
                try:
                    total += os.path.getsize(os.path.join(base, n))
                except OSError:
                    pass
    return total


def wait_until(pred, timeout=10.0, step=0.01):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if pred():
            return True
        time.sleep(step)
    return pred()


class Server:
    def __init__(self, pkg_parent, base):
        self.pkg_parent, self.base = pkg_parent, base
        self.tmp = os.path.join(base, "tmp")
        os.makedirs(self.tmp, exist_ok=True)
        self.log = open(os.path.join(base, "server.log"), "ab")

    def start(self):
        env = {k: v for k, v in os.environ.items() if not k.startswith(("INSTAGRAM_", "YTDLP_", "FACEBOOK_"))}
        env.update(TMPDIR=self.tmp, INSTLOADER_ALLOW_ANONYMOUS="true", PYTHONDONTWRITEBYTECODE="1",
                   PYTHONUNBUFFERED="1", INSTAGRAM_SESSION_FILE=os.path.join(self.base, "data", "session.json"))
        self.proc = subprocess.Popen(
            [sys.executable, os.path.join(HERE, "bench_server.py"), self.pkg_parent],
            env=env, stdout=subprocess.PIPE, stderr=self.log, cwd=self.base)
        line = self.proc.stdout.readline().decode()
        if not line.startswith("PORT="):
            self.proc.kill()
            raise SystemExit(f"server did not start: {line!r}")
        self.port = int(line.split("=")[1])
        self.ps = psutil.Process(self.proc.pid)

        def ready():
            try:
                return self.get("/")[0] == 200
            except OSError:
                return False
        if not wait_until(ready, 20):
            self.proc.kill()
            raise SystemExit("server not ready")
        return self

    def get(self, path, timeout=30):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=timeout)
        try:
            conn.request("GET", path)
            r = conn.getresponse()
            return r.status, r.read()
        finally:
            conn.close()

    def raw(self, path, rcvbuf=None):
        s = socket.socket()
        if rcvbuf:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, rcvbuf)
        s.settimeout(30)
        s.connect(("127.0.0.1", self.port))
        s.sendall(f"GET {path} HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n".encode())
        return s

    def snapshot(self):
        return {"fds": self.ps.num_fds(), "threads": self.ps.num_threads(),
                "rss_kb": self.ps.memory_info().rss // 1024,
                "workdirs": len(workdirs(self.tmp)), "bytes": tree_bytes(self.tmp)}

    def stop(self, sig=signal.SIGTERM):
        if self.proc.poll() is None:
            self.proc.send_signal(sig)
            try:
                self.proc.wait(10)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait(10)
        self.proc.stdout.close()


def rst_close(s):
    s.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
    s.close()


def video(url):
    return "/video?url=" + quote(url, safe="")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--run", type=int, default=1)
    ap.add_argument("--target", default=os.path.join(ROOT, "instloader"))
    ap.add_argument("--cycles", type=int, default=100)
    ap.add_argument("--label", default="", help="file name tag for a non-default target, e.g. base_")
    ap.add_argument("--out-dir", default=os.environ.get("BENCH_RESULTS"))
    args = ap.parse_args()

    work = os.path.realpath(tempfile.mkdtemp(prefix="instloader-sim-"))
    target = os.path.abspath(args.target)
    if os.path.basename(target) == "instloader":
        pkg_parent = os.path.dirname(target)
    else:
        pkg_parent = os.path.join(work, "target_" + hashlib.sha1(target.encode()).hexdigest()[:8])
        os.makedirs(pkg_parent, exist_ok=True)
        os.symlink(target, os.path.join(pkg_parent, "instloader"))
    tag = args.label
    base = tempfile.mkdtemp(prefix="sim-", dir=work)
    rng = random.Random(args.run)
    out = {}
    srv = Server(pkg_parent, base).start()
    try:
        out["cold_start"] = srv.snapshot()
        t0 = time.perf_counter()
        srv.get(video(f"stub://ok/?size={SMALL}"))
        out["cold_first_request_ms"] = round((time.perf_counter() - t0) * 1000, 2)
        for _ in range(5):
            srv.get(video(f"stub://ok/?size={SMALL}"))
        time.sleep(0.3)
        out["before"] = srv.snapshot()

        n = args.cycles
        kinds = (["mid_body"] * round(n * .05) + ["pre_response"] * round(n * .05) + ["dlerror"] * round(n * .05)
                 + ["boom"] * round(n * .04) + ["enospc"] * round(n * .03))
        kinds += ["ok"] * (n - len(kinds))
        rng.shuffle(kinds)

        ok_ms, requests, successes, retries, statuses = [], 0, 0, 0, {}
        peak_dirs = peak_bytes = 0
        interrupted = {"mid_body": [], "pre_response": []}

        def plain():
            nonlocal requests
            requests += 1
            t = time.perf_counter()
            status, body = srv.get(video(f"stub://ok/?size={SMALL}"))
            statuses[status] = statuses.get(status, 0) + 1
            if status == 200 and len(body) == SMALL:
                ok_ms.append((time.perf_counter() - t) * 1000)
                return True
            return False

        t_all = time.perf_counter()
        for kind in kinds:
            done = False
            if kind == "ok":
                done = plain()
            elif kind == "mid_body":
                requests += 1
                s = srv.raw(video(f"stub://ok/?size={BIG}&sparse=1"), rcvbuf=8192)
                want, got = rng.randint(1, 64) * 1024, 0
                while got < want:
                    chunk = s.recv(min(4096, want - got))
                    if not chunk:
                        break
                    got += len(chunk)
                interrupted["mid_body"].append(got)
                rst_close(s)
            elif kind == "pre_response":
                requests += 1
                s = srv.raw(video(f"stub://ok/?size={SMALL}&delay=0.3"))
                wait = rng.uniform(0.02, 0.28)
                time.sleep(wait)
                interrupted["pre_response"].append(round(wait, 3))
                rst_close(s)
            else:
                requests += 1
                status, _ = srv.get(video(f"stub://{kind}/?size={SMALL}"))
                statuses[status] = statuses.get(status, 0) + 1
            peak_dirs = max(peak_dirs, len(workdirs(srv.tmp)))
            peak_bytes = max(peak_bytes, tree_bytes(srv.tmp))
            tries = 0
            while not done and tries < 2:
                tries += 1
                retries += 1
                done = plain()
            successes += done
        out["wall_s"] = round(time.perf_counter() - t_all, 2)

        t_settle = time.perf_counter()
        settled = wait_until(lambda: not workdirs(srv.tmp), 10)
        out["settle_s"] = round(time.perf_counter() - t_settle, 3)
        time.sleep(0.5)
        out["after"] = srv.snapshot()
        ok_ms.sort()
        q = statistics.quantiles(ok_ms, n=100, method="inclusive")
        out.update(
            cycles=n, plan={k: kinds.count(k) for k in sorted(set(kinds))}, jobs_succeeded=successes,
            requests_total=requests, retries=retries, requests_per_success=round(requests / max(successes, 1), 3),
            http_statuses=dict(sorted(statuses.items())), ok_ms_p50=round(q[49], 2), ok_ms_p95=round(q[94], 2),
            ok_ms_max=round(ok_ms[-1], 2), peak_workdirs_between_jobs=peak_dirs,
            peak_bytes_between_jobs=peak_bytes, workdirs_settled_to_zero=settled,
            mid_body_bytes_read=interrupted["mid_body"], pre_response_closed_after_s=interrupted["pre_response"],
        )

        # kill phase: SIGKILL during a download, then restart on the same temp dir
        s = srv.raw(video(f"stub://ok/?size={SMALL}&delay=30"))
        wait_until(lambda: tree_bytes(srv.tmp) == SMALL, 5)
        srv.stop(signal.SIGKILL)
        s.close()
        out["after_sigkill"] = {"workdirs": len(workdirs(srv.tmp)), "bytes": tree_bytes(srv.tmp)}
        srv = Server(pkg_parent, base).start()
        out["after_restart"] = {"workdirs": len(workdirs(srv.tmp)), "bytes": tree_bytes(srv.tmp)}
        with open(os.path.join(base, "server.log"), errors="replace") as f:
            log = f.read()
        out["server_log_tracebacks"] = log.count("Traceback (most recent call last)")
        out["server_log_netguard_blocks"] = log.count("network blocked by test guard")
    finally:
        srv.stop()
        srv.log.close()
        shutil.rmtree(work, ignore_errors=True)

    from importlib.metadata import version
    lines = [
        f"run = {args.run}", f"target = {os.path.relpath(target, ROOT) if target.startswith(ROOT + os.sep) else os.path.basename(os.path.dirname(target)) + '/instloader'}",
        f"python = {platform.python_version()} {platform.system()} {platform.machine()}",
        "versions = " + ", ".join(f"{p} {version(p)}" for p in
                                  ("fastapi", "starlette", "uvicorn", "anyio", "uvloop", "httptools", "psutil")),
        f"seed = {args.run}", f"file_bytes = {SMALL}",
    ] + [f"{k} = {v}" for k, v in out.items()]
    problems = []
    if out["jobs_succeeded"] < out["cycles"]:
        problems.append(f"only {out['jobs_succeeded']} of {out['cycles']} jobs succeeded")
    if out["after"]["workdirs"]:
        problems.append(f"{out['after']['workdirs']} work directories left after the cycles")
    if out["after_restart"]["workdirs"]:
        problems.append(f"{out['after_restart']['workdirs']} work directories left after kill and restart")
    if out["server_log_netguard_blocks"]:
        problems.append("the server tried to reach the network")
    lines.append("verdict = " + ("FAIL: " + "; ".join(problems) if problems else "ok"))
    print("\n".join(lines))
    if args.out_dir:
        os.makedirs(args.out_dir, exist_ok=True)
        path = os.path.join(args.out_dir, f"sim_{tag}run_{args.run}.txt")
        with open(path, "w") as f:
            f.write("\n".join(lines) + "\n")
        print(f"-> {path}")
    if problems:
        raise SystemExit(1)


if __name__ == "__main__":
    main()
