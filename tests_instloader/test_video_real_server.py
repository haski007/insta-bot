"""Scenario C (real uvicorn on 127.0.0.1): disconnects, kill, descriptors."""
import os
import time

import psutil
import pytest

from conftest import BenchServer, hard_close, tree_bytes, wait_until, workdirs

BIG = 32 * 1024 * 1024  # sparse stand-in: 0 blocks on disk, far larger than loopback socket buffers


def test_success_over_real_http(live_server, bench_tmp):
    status, headers, body = live_server.get("/video?url=stub%3A%2F%2Fok%2F%3Fsize%3D65536")
    assert status == 200 and len(body) == 65536
    assert headers["content-length"] == "65536"
    assert wait_until(lambda: not workdirs(bench_tmp))


def test_client_disconnects_before_handler_finishes(live_server, bench_tmp, observe):
    s = live_server.raw("/video?url=stub%3A%2F%2Fok%2F%3Fsize%3D65536%26delay%3D1.0")
    assert wait_until(lambda: any(l.startswith("start") for l in live_server.event_lines()))
    assert len(workdirs(bench_tmp)) == 1
    hard_close(s)
    t0 = time.monotonic()
    # the download is not cancelled: it runs to completion in the worker thread
    assert wait_until(lambda: any(l.startswith("done") for l in live_server.event_lines()), timeout=5)
    observe("download kept running after disconnect for s", round(time.monotonic() - t0, 2))
    assert wait_until(lambda: not workdirs(bench_tmp), timeout=5)
    assert "Traceback" not in live_server.log()


def test_client_disconnects_mid_body(live_server, bench_tmp, observe):
    s = live_server.raw(f"/video?url=stub%3A%2F%2Fok%2F%3Fsize%3D{BIG}%26sparse%3D1", rcvbuf=8192)
    got = b""
    while b"\r\n\r\n" not in got or len(got) < 4096:
        chunk = s.recv(4096)
        assert chunk
        got += chunk
    assert got.startswith(b"HTTP/1.1 200")
    time.sleep(0.2)  # let the server fill the socket buffers and block
    assert len(workdirs(bench_tmp)) == 1, "server finished before the client closed: not a mid-body test"
    observe("mid-body: bytes read by client before close", len(got))
    hard_close(s)
    assert wait_until(lambda: not workdirs(bench_tmp), timeout=5)
    assert "Traceback" not in live_server.log()
    # server is still healthy
    assert live_server.get("/")[0] == 200


def test_client_half_reads_then_closes_gracefully(live_server, bench_tmp):
    s = live_server.raw(f"/video?url=stub%3A%2F%2Fok%2F%3Fsize%3D{BIG}%26sparse%3D1", rcvbuf=8192)
    assert s.recv(2048)
    time.sleep(0.1)
    assert len(workdirs(bench_tmp)) == 1
    s.close()  # FIN instead of RST
    assert wait_until(lambda: not workdirs(bench_tmp), timeout=5)


def test_stalled_client_holds_workdir_until_it_goes_away_observed(live_server, bench_tmp, observe):
    """A client that stops reading but keeps the socket open pins the workdir (no server-side send timeout)."""
    s = live_server.raw(f"/video?url=stub%3A%2F%2Fok%2F%3Fsize%3D{BIG}%26sparse%3D1", rcvbuf=8192)
    assert s.recv(1024)
    time.sleep(1.5)
    observe("stalled client: workdirs after 1.5 s", len(workdirs(bench_tmp)))
    observe("stalled client: bytes pinned (apparent size)", tree_bytes(bench_tmp))
    assert len(workdirs(bench_tmp)) == 1
    hard_close(s)
    assert wait_until(lambda: not workdirs(bench_tmp), timeout=5)


def test_descriptors_and_threads_stable_over_60_requests(live_server, bench_tmp, observe):
    p = psutil.Process(live_server.proc.pid)
    paths = ["/video?url=stub%3A%2F%2Fok%2F%3Fsize%3D4096", "/video?url=stub%3A%2F%2Fdlerror%2F",
             "/video?url=stub%3A%2F%2Fboom%2F"]
    for i in range(6):  # warm-up: thread pool, lazy imports
        live_server.get(paths[i % 3])
    time.sleep(0.2)
    fds0, thr0 = p.num_fds(), p.num_threads()
    for i in range(60):
        live_server.get(paths[i % 3])
    for _ in range(5):
        s = live_server.raw(f"/video?url=stub%3A%2F%2Fok%2F%3Fsize%3D{BIG}%26sparse%3D1", rcvbuf=8192)
        s.recv(1024)
        hard_close(s)
    assert wait_until(lambda: not workdirs(bench_tmp), timeout=5)
    time.sleep(0.3)
    fds1, thr1 = p.num_fds(), p.num_threads()
    observe("fds before/after 65 requests", (fds0, fds1))
    observe("threads before/after 65 requests", (thr0, thr1))
    assert fds1 <= fds0 + 1
    assert thr1 <= thr0 + 4  # pool may grow by a few workers; a leak would grow with the request count


@pytest.mark.regression
def test_workdir_orphaned_by_kill_is_removed_on_next_start(live_server, bench_tmp, observe):
    """SIGKILL (OOM killer, `docker kill`, stop timeout) during a download cannot run any
    cleanup; the same temp dir is reused when the container restarts."""
    s = live_server.raw("/video?url=stub%3A%2F%2Fok%2F%3Fsize%3D65536%26delay%3D30")
    assert wait_until(lambda: len(workdirs(bench_tmp)) == 1 and tree_bytes(bench_tmp) == 65536)
    live_server.kill()
    s.close()
    observe("after SIGKILL mid-download: workdirs, bytes", (len(workdirs(bench_tmp)), tree_bytes(bench_tmp)))
    assert len(workdirs(bench_tmp)) == 1

    unrelated = os.path.join(bench_tmp, "not-ours")
    os.makedirs(unrelated)
    second = BenchServer(bench_tmp, log_name="server2.log").start()
    try:
        observe("after restart: workdirs, bytes", (len(workdirs(bench_tmp)), tree_bytes(bench_tmp)))
        assert workdirs(bench_tmp) == []
        assert os.path.isdir(unrelated)
        # and the restarted server still serves
        status, _h, body = second.get("/video?url=stub%3A%2F%2Fok%2F%3Fsize%3D1024")
        assert status == 200 and len(body) == 1024
    finally:
        second.stop()


def test_second_process_on_the_same_temp_dir_leaves_a_running_download_alone(live_server, bench_tmp):
    """The startup sweep must only run when no other server process uses the temp dir
    (a second worker, a reload): the first one's download is still in flight."""
    s = live_server.raw("/video?url=stub%3A%2F%2Fok%2F%3Fsize%3D65536%26delay%3D2.0")
    assert wait_until(lambda: len(workdirs(bench_tmp)) == 1 and tree_bytes(bench_tmp) == 65536)
    second = BenchServer(bench_tmp, log_name="server2.log").start()
    try:
        assert len(workdirs(bench_tmp)) == 1 and tree_bytes(bench_tmp) == 65536
        data = b""
        while chunk := s.recv(65536):
            data += chunk
        assert data.startswith(b"HTTP/1.1 200"), data[:200]
        assert len(data) > 65536
    finally:
        s.close()
        second.stop()
    assert wait_until(lambda: not workdirs(bench_tmp), timeout=5)
