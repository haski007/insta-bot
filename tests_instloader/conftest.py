"""Offline bench for the instloader service.

- Outbound network is blocked (netguard); every test asserts nothing was blocked.
- TMPDIR / tempfile dir is a per-test directory under a scratch directory
  (BENCH_WORK, default: a fresh system temp dir removed at the end), so leftover
  `ytdlp-*` workdirs are countable. Nothing is written into the repository.
- BENCH_RESULTS=<dir> keeps the measured facts (observed_<target>.txt).
- BENCH_TARGET=<package dir> selects the code under test (default <repo>/instloader).
"""
import glob
import hashlib
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time

sys.dont_write_bytecode = True

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)  # repository root: holds the `instloader` package
_OWN_WORK = not os.environ.get("BENCH_WORK")
WORK = os.path.realpath(os.environ.get("BENCH_WORK") or tempfile.mkdtemp(prefix="instloader-bench-"))
RESULTS = os.path.realpath(os.environ.get("BENCH_RESULTS") or os.path.join(WORK, "results"))
os.makedirs(WORK, exist_ok=True)
os.makedirs(RESULTS, exist_ok=True)

TARGET = os.path.abspath(os.environ.get("BENCH_TARGET") or os.path.join(ROOT, "instloader"))
if os.path.basename(TARGET) == "instloader":
    PKG_PARENT = os.path.dirname(TARGET)
else:  # e.g. instloader.orig -> importable as `instloader` through a symlink
    PKG_PARENT = os.path.join(WORK, "target_" + hashlib.sha1(TARGET.encode()).hexdigest()[:8])
    os.makedirs(PKG_PARENT, exist_ok=True)
    link = os.path.join(PKG_PARENT, "instloader")
    if not os.path.islink(link):
        os.symlink(TARGET, link)
TARGET_NAME = os.path.basename(TARGET)

sys.path.insert(0, HERE)
sys.path.insert(0, PKG_PARENT)

import netguard  # noqa: E402

netguard.install()

# Startup must not need network or real credentials.
for _k in list(os.environ):
    if _k.startswith(("INSTAGRAM_", "YTDLP_", "FACEBOOK_")) or _k.lower() in (
        "http_proxy", "https_proxy", "all_proxy", "no_proxy",
    ):
        del os.environ[_k]
os.environ["INSTLOADER_ALLOW_ANONYMOUS"] = "true"
os.environ["NO_PROXY"] = "*"  # macOS system proxy settings must not affect loopback tests

import pytest  # noqa: E402
import requests  # noqa: E402
import instaloader  # noqa: E402
from fastapi.testclient import TestClient  # noqa: E402

import instloader.downloader as downloader  # noqa: E402
import instloader.server as server  # noqa: E402
import instloader.social as social  # noqa: E402
from ydl_stub import FakeYDL  # noqa: E402

OBSERVED = os.path.join(RESULTS, f"observed_{TARGET_NAME}.txt")


def pytest_configure(config):
    config.addinivalue_line("markers", "regression: fails on the code before the fix (commit c1535b0), passes after it")
    open(OBSERVED, "w").close()


def pytest_sessionfinish(session, exitstatus):
    if _OWN_WORK:
        shutil.rmtree(WORK, ignore_errors=True)


def pytest_report_header(config):
    return f"instloader bench: target={TARGET} tmp={WORK}"


@pytest.fixture
def observe(request):
    """Append a measured (not asserted) fact to $BENCH_RESULTS/observed_<target>.txt."""
    def _observe(key, value):
        with open(OBSERVED, "a") as f:
            f.write(f"{request.node.name} | {key} = {value}\n")
    return _observe


def workdirs(tmp):
    return sorted(glob.glob(os.path.join(tmp, "ytdlp-*")))


def tree_bytes(tmp):
    total = 0
    for d in workdirs(tmp):
        for base, _dirs, files in os.walk(d):
            for name in files:
                try:
                    total += os.path.getsize(os.path.join(base, name))
                except OSError:
                    pass
    return total


def wait_until(predicate, timeout=5.0, step=0.02):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return True
        time.sleep(step)
    return predicate()


@pytest.fixture(autouse=True)
def bench_tmp(request, monkeypatch):
    """Per-test temp root inside the scratch directory; tempfile + TMPDIR point at <root>/tmp."""
    root = tempfile.mkdtemp(prefix="t-", dir=WORK)
    tmp = os.path.join(root, "tmp")
    os.makedirs(tmp)
    monkeypatch.setenv("TMPDIR", tmp)
    monkeypatch.setattr(tempfile, "tempdir", tmp)
    monkeypatch.setenv("INSTAGRAM_SESSION_FILE", os.path.join(root, "data", "session.json"))
    monkeypatch.setenv("INSTAGRAM_SESSION_FILE_2", os.path.join(root, "data", "session_2.json"))
    probe = os.path.join(root, "no-secrets")
    monkeypatch.setattr(downloader, "HOST_SESSION_IMPORT", os.path.join(probe, "session.json"))
    monkeypatch.setattr(downloader, "_host_session_import_path",
                        lambda suffix: os.path.join(probe, f"session{suffix}.json"))
    monkeypatch.setattr(social, "YTDLP_COOKIES_FILE", os.path.join(probe, "youtube_cookies.txt"))
    monkeypatch.setattr(social, "FACEBOOK_COOKIES_FILE", os.path.join(probe, "facebook_cookies.txt"))
    # fresh account state for every test
    monkeypatch.setattr(downloader, "_L", None)
    monkeypatch.setattr(downloader, "_ACCOUNT_POOL", None)
    monkeypatch.setattr(downloader, "_rotation_counter", 0)
    monkeypatch.setattr(downloader, "_EXTRA_ACCOUNTS", {})
    monkeypatch.setattr(downloader, "_ALL_ACCOUNTS", [])
    monkeypatch.setattr(downloader, "_account_cooldown_until", {})
    FakeYDL.events.clear()
    FakeYDL.opts_seen.clear()
    netguard.BLOCKED.clear()
    yield tmp
    blocked = list(netguard.BLOCKED)
    shutil.rmtree(root, ignore_errors=True)
    assert not blocked, f"code under test tried to reach the network: {blocked}"


@pytest.fixture
def two_accounts(monkeypatch):
    monkeypatch.setenv("INSTAGRAM_USERNAME", "fixture_acc_one")
    monkeypatch.setenv("INSTAGRAM_USERNAME_2", "fixture_acc_two")
    # rebuild the pool lazily on the next request, whatever the fixture order was
    monkeypatch.setattr(downloader, "_L", None)
    monkeypatch.setattr(downloader, "_ACCOUNT_POOL", None)
    monkeypatch.setattr(downloader, "_ALL_ACCOUNTS", [])
    monkeypatch.setattr(downloader, "_EXTRA_ACCOUNTS", {})
    downloader.get_account_pool()  # production builds the pool in the startup hook, before serving


class FakeResp:
    def __init__(self, status=200, json_data=None, text=None, headers=None, url=""):
        self.status_code = status
        self._json = json_data
        self.text = text if text is not None else (json.dumps(json_data) if json_data is not None else "")
        self.headers = headers if headers is not None else {
            "content-type": "application/json" if json_data is not None else "text/html; charset=utf-8"
        }
        self.url = url

    @property
    def is_redirect(self):
        return self.status_code in (301, 302, 303, 307, 308) and "Location" in self.headers

    def json(self):
        if self._json is None:
            raise ValueError("not json")
        return self._json


LOGIN_WALL_HTML = "<html><head><title>Login</title></head><body>Log in to continue</body></html>"


def web_item(code="Cfixture001", video=True, carousel=0):
    def slide(i, is_video):
        s = {"image_versions2": {"candidates": [{"url": f"https://cdn.invalid/{code}/{i}.jpg"}]}}
        if is_video:
            s["video_versions"] = [{"url": f"https://cdn.invalid/{code}/{i}.mp4"}]
        return s
    item = {"code": code, "caption": {"text": "fixture caption"}, "user": {"username": "fixture_owner"},
            "taken_at": 1700000000, "like_count": 5, "comment_count": 2}
    if carousel:
        item["media_type"] = 8
        item["carousel_media"] = [slide(i, i % 2 == 0) for i in range(carousel)]
    else:
        item["media_type"] = 2 if video else 1
        item.update(slide(0, video))
    return item


class Upstream:
    """Replaces requests.Session.request, Post.from_shortcode and StoryItem.from_mediaid.

    Handlers take (account_label, url) and return a FakeResp or raise. Every
    upstream attempt is recorded in .calls as (kind, account_label, url).
    """

    def __init__(self):
        self.calls = []
        self._lock = threading.Lock()
        self.web_api = lambda acc, url: FakeResp(404, {"message": "Media not found or unavailable", "status": "fail"})
        self.html = lambda acc, url: FakeResp(200, text=LOGIN_WALL_HTML)
        self.oembed = lambda acc, url: FakeResp(404, text="")
        self.threads = lambda acc, url: FakeResp(404, text="")

        def _nf(acc, arg):
            raise instaloader.exceptions.QueryReturnedNotFoundException("Fetching Post metadata failed.")
        self.graphql = _nf
        self.story_item = _nf

    def _account(self, session):
        for suffix, loader in downloader._ALL_ACCOUNTS:
            if loader.context._session is session:
                return downloader._account_label(suffix)
        return "-"

    def _record(self, kind, acc, url):
        with self._lock:
            self.calls.append((kind, acc, url))

    def kinds(self):
        return [c[0] for c in self.calls]

    def count(self, kind=None, acc=None):
        return sum(1 for k, a, _ in self.calls if (kind is None or k == kind) and (acc is None or a == acc))

    def request(self, session, method, url, **kwargs):
        if "/api/v1/media/" in url:
            kind = "web_api"
        elif "/oembed/" in url:
            kind = "oembed"
        elif "instagram.com/p/" in url or "instagram.com/reel/" in url:
            kind = "html"
        else:
            kind = "threads"
        acc = self._account(session)
        self._record(kind, acc, url)
        resp = getattr(self, kind)(acc, url)
        if not resp.url:
            resp.url = url
        return resp


@pytest.fixture
def upstream(monkeypatch):
    up = Upstream()

    def fake_request(self, method, url, **kwargs):
        return up.request(self, method, url, **kwargs)

    def fake_from_shortcode(context, shortcode):
        acc = next((downloader._account_label(s) for s, l in downloader._ALL_ACCOUNTS if l.context is context), "-")
        up._record("graphql", acc, shortcode)
        return up.graphql(acc, shortcode)

    def fake_from_mediaid(context, mediaid):
        acc = next((downloader._account_label(s) for s, l in downloader._ALL_ACCOUNTS if l.context is context), "-")
        up._record("story_item", acc, str(mediaid))
        return up.story_item(acc, mediaid)

    def fake_get(self, url, **kwargs):
        return up.request(self, "GET", url, **kwargs)

    # Instaloader binds `session.request = partial(...)` per instance, so service
    # code calling session.get() is intercepted at Session.get; module-level
    # requests.get() (Threads) is intercepted at Session.request.
    monkeypatch.setattr(requests.Session, "get", fake_get)
    monkeypatch.setattr(requests.Session, "request", fake_request)
    monkeypatch.setattr(instaloader.Post, "from_shortcode", staticmethod(fake_from_shortcode))
    monkeypatch.setattr(instaloader.StoryItem, "from_mediaid", staticmethod(fake_from_mediaid))
    # the 0.8-1.6 s "gentle backoff" before the HTML scrape; tests that measure time undo this
    monkeypatch.setattr(downloader.random, "uniform", lambda a, b: 0.0)
    return up


@pytest.fixture
def fake_ydl(monkeypatch):
    monkeypatch.setattr(social, "YoutubeDL", FakeYDL)
    return FakeYDL


@pytest.fixture
def client(bench_tmp):
    with TestClient(server.app, raise_server_exceptions=False) as c:
        yield c


class BenchServer:
    """Real uvicorn subprocess (bench_server.py) on an ephemeral 127.0.0.1 port."""

    def __init__(self, tmp, pkg_parent=PKG_PARENT, log_name="server.log"):
        self.tmp = tmp
        self.pkg_parent = pkg_parent
        self.events = os.path.join(os.path.dirname(tmp), "events.txt")
        self.log_path = os.path.join(os.path.dirname(tmp), log_name)
        self.proc = None
        self.port = None

    def start(self):
        env = {k: v for k, v in os.environ.items()
               if not k.startswith(("INSTAGRAM_", "YTDLP_", "FACEBOOK_"))}
        env.update({
            "TMPDIR": self.tmp,
            "BENCH_EVENTS": self.events,
            "INSTLOADER_ALLOW_ANONYMOUS": "true",
            "INSTAGRAM_SESSION_FILE": os.path.join(os.path.dirname(self.tmp), "data", "session.json"),
            "PYTHONDONTWRITEBYTECODE": "1",
            "PYTHONUNBUFFERED": "1",
        })
        self._log = open(self.log_path, "ab")
        self.proc = subprocess.Popen(
            [sys.executable, os.path.join(HERE, "bench_server.py"), self.pkg_parent],
            env=env, stdout=subprocess.PIPE, stderr=self._log, cwd=os.path.dirname(self.tmp),
        )
        try:
            line = self.proc.stdout.readline().decode()
            assert line.startswith("PORT="), f"server did not start: {line!r} {self.log()[-2000:]}"
            self.port = int(line.split("=", 1)[1])
            assert wait_until(self._ready, timeout=20), f"server not ready: {self.log()[-2000:]}"
        except BaseException:
            self.kill()  # never leave the subprocess behind
            raise
        return self

    def _ready(self):
        if self.proc.poll() is not None:
            raise AssertionError(f"server exited rc={self.proc.returncode}: {self.log()[-2000:]}")
        try:
            status, _h, _b = self.get("/")
            return status == 200
        except OSError:
            return False

    def log(self):
        try:
            with open(self.log_path, "r", errors="replace") as f:
                return f.read()
        except OSError:
            return ""

    def event_lines(self):
        try:
            with open(self.events) as f:
                return f.read().splitlines()
        except OSError:
            return []

    def get(self, path, timeout=30):
        import http.client
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=timeout)
        try:
            conn.request("GET", path)
            r = conn.getresponse()
            return r.status, dict(r.getheaders()), r.read()
        finally:
            conn.close()

    def raw(self, path, rcvbuf=None):
        """Open a raw socket and send a GET; caller reads/closes as it likes."""
        s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        if rcvbuf:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, rcvbuf)
        s.settimeout(30)
        s.connect(("127.0.0.1", self.port))
        s.sendall(f"GET {path} HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n".encode())
        return s

    def kill(self):
        if self.proc and self.proc.poll() is None:
            self.proc.send_signal(signal.SIGKILL)
            self.proc.wait(10)

    def stop(self):
        if self.proc and self.proc.poll() is None:
            self.proc.send_signal(signal.SIGTERM)
            try:
                self.proc.wait(10)
            except subprocess.TimeoutExpired:
                self.kill()
        if self.proc:
            self.proc.stdout.close()
            self._log.close()


def hard_close(sock):
    """Close with RST, like a caller that abandons the body."""
    import struct
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
    sock.close()


@pytest.fixture
def live_server(bench_tmp):
    srv = BenchServer(bench_tmp).start()
    yield srv
    srv.stop()
