"""What the production HTTP adapter (Retry total=3, backoff 1.0, status_forcelist 403/429/5xx)
does on a hanging or rate-limiting upstream. Measured against a loopback server with the
session built by the service's own `_create_instaloader_account`; observation only."""
import http.server
import socket
import threading
import time

import pytest
import requests

import instloader.downloader as downloader
from conftest import FakeResp

SC = "Cfixture001"


class _Upstream(http.server.ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, mode):
        self.mode = mode
        self.hits = []
        super().__init__(("127.0.0.1", 0), _Handler)


class _Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.server.hits.append(time.monotonic())
        if self.server.mode == "hang":
            time.sleep(1.0)
            return
        body = b'{"message": "Please wait a few minutes before you try again.", "status": "fail"}'
        self.send_response(429)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass


@pytest.fixture
def loopback():
    servers = []

    def start(mode):
        srv = _Upstream(mode)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        servers.append(srv)
        return srv
    yield start
    for srv in servers:
        srv.shutdown()
        srv.server_close()


def test_hanging_upstream_is_tried_four_times_per_get(loopback, observe):
    srv = loopback("hang")
    session = downloader._create_instaloader_account("").context._session
    url = f"http://127.0.0.1:{srv.server_address[1]}/api/v1/media/3140199999999999999/info/"
    t0 = time.monotonic()
    with pytest.raises(requests.RequestException) as ei:
        session.get(url, timeout=0.2, allow_redirects=False)
    elapsed = time.monotonic() - t0
    observe("hang: connection attempts for one session.get", len(srv.hits))
    observe("hang: elapsed_s with timeout=0.2 (prod uses 20)", round(elapsed, 2))
    observe("hang: exception text", f"{type(ei.value).__name__}: {str(ei.value)[:160]}")
    assert len(srv.hits) == 4  # 1 + Retry(total=3)
    assert elapsed >= 4 * 0.2


def test_429_upstream_is_tried_four_times_per_get(loopback, observe):
    srv = loopback("429")
    session = downloader._create_instaloader_account("").context._session
    url = f"http://127.0.0.1:{srv.server_address[1]}/api/v1/media/1/info/"
    t0 = time.monotonic()
    with pytest.raises(requests.RequestException) as ei:
        session.get(url, timeout=5, allow_redirects=False)
    elapsed = time.monotonic() - t0
    observe("429: requests sent for one session.get", len(srv.hits))
    observe("429: elapsed_s (urllib3 backoff)", round(elapsed, 2))
    observe("429: exception text", f"{type(ei.value).__name__}: {str(ei.value)[:160]}")
    assert len(srv.hits) == 4
    assert downloader._rate_limited_error(str(ei.value))


def test_plain_timeout_with_unlucky_media_id_is_classified_as_rate_limit_observed(
        loopback, client, two_accounts, observe, request):
    """The requests error text contains the request path, i.e. the numeric media id; the
    rate-limit classifier is a substring match on "429"/"401"/"403"."""
    srv = loopback("hang")
    session = downloader._create_instaloader_account("").context._session
    mediaid = downloader.shortcode_to_mediaid(SC)
    with pytest.raises(requests.RequestException) as ei:
        session.get(f"http://127.0.0.1:{srv.server_address[1]}/api/v1/media/{mediaid}/info/", timeout=0.1)
    plain = str(ei.value)
    assert str(mediaid) in plain
    assert not downloader._rate_limited_error(plain.replace(str(srv.server_address[1]), "443"))

    unlucky = plain.replace(str(mediaid), "3140199999999999999").replace(str(srv.server_address[1]), "443")

    upstream = request.getfixturevalue("upstream")  # only now replace Session.get with the stub

    def web_api(acc, url):
        raise requests.ConnectionError(unlucky)
    upstream.web_api = web_api
    r = client.get("/media", params={"shortcode": SC})
    cooling = [downloader._is_cooling_down(l) for _, l in downloader._ALL_ACCOUNTS]
    observe("timeout text with '401' inside the media id -> status", r.status_code)
    observe("timeout text with '401' inside the media id -> accounts cooling down", cooling)
    observe("timeout text with '401' inside the media id -> upstream calls", upstream.kinds())
    assert r.status_code in (429, 502)
