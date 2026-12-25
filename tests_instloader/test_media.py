"""Scenario A: GET /media."""
import time

import instaloader
import pytest
import requests

import instloader.downloader as downloader
from conftest import FakeResp, LOGIN_WALL_HTML, web_item

SC = "Cfixture001"


class FakePost:
    def __init__(self, slides=0, video=True):
        self.typename = "GraphSidecar" if slides else ("GraphVideo" if video else "GraphImage")
        self.is_video = video
        self.url = "https://cdn.invalid/gql/0.jpg"
        self.video_url = "https://cdn.invalid/gql/0.mp4" if video else None
        self.caption = "gql caption"
        self.owner_username = "gql_owner"
        self.likes = 1
        self.comments = 2
        self.date_utc = None
        self._slides = slides

    def get_sidecar_nodes(self):
        class Node:
            def __init__(self, i):
                self.is_video = False
                self.display_url = f"https://cdn.invalid/gql/{i}.jpg"
                self.video_url = None
        return [Node(i) for i in range(self._slides)]


def test_success_single_video(client, upstream):
    upstream.web_api = lambda acc, url: FakeResp(200, {"items": [web_item(SC)]})
    r = client.get("/media", params={"shortcode": SC})
    assert r.status_code == 200
    body = r.json()
    assert body["shortcode"] == SC and body["is_video"] is True
    assert body["video_url"].endswith(".mp4") and body["owner"] == "fixture_owner"
    assert len(body["media"]) == 1
    assert upstream.kinds() == ["web_api"]


def test_success_carousel(client, upstream):
    upstream.web_api = lambda acc, url: FakeResp(200, {"items": [web_item(SC, carousel=3)]})
    r = client.get("/media", params={"shortcode": SC})
    assert r.status_code == 200
    media = r.json()["media"]
    assert [m["is_video"] for m in media] == [True, False, True]
    assert upstream.kinds() == ["web_api"]


def test_success_falls_back_to_graphql_carousel(client, upstream):
    upstream.graphql = lambda acc, sc: FakePost(slides=4)
    r = client.get("/media", params={"shortcode": SC})
    assert r.status_code == 200
    assert len(r.json()["media"]) == 4
    assert upstream.kinds() == ["web_api", "graphql"]


def test_success_falls_back_to_html_scrape(client, upstream):
    upstream.html = lambda acc, url: FakeResp(
        200, text='<meta property="og:video" content="https://cdn.invalid/og.mp4">'
                  '<meta property="og:image" content="https://cdn.invalid/og.jpg">')
    r = client.get("/media", params={"shortcode": SC})
    assert r.status_code == 200 and r.json()["video_url"] == "https://cdn.invalid/og.mp4"
    assert upstream.kinds() == ["web_api", "graphql", "html"]


def test_missing_shortcode_param_is_422(client, upstream):
    assert client.get("/media").status_code == 422
    assert upstream.calls == []


@pytest.mark.regression
@pytest.mark.parametrize("shortcode", ["abc!def", "", "../accounts/edit", "Cabc 123", "Cabc/../x", "Cabc?x=1"])
def test_malformed_shortcode_makes_no_upstream_call(client, upstream, observe, shortcode):
    """Garbage input must not be sent upstream with the logged-in session."""
    r = client.get("/media", params={"shortcode": shortcode})
    observe(f"shortcode={shortcode!r} status", r.status_code)
    observe(f"shortcode={shortcode!r} upstream calls", upstream.kinds())
    assert r.status_code == 502  # same status the service already returned for these
    assert r.json()["detail"]
    assert upstream.calls == []


def test_very_long_shortcode_observed(client, upstream, observe):
    """300 chars of valid alphabet: recorded only (no proven upper bound for real shortcodes)."""
    r = client.get("/media", params={"shortcode": "A" * 300})
    observe("300-char shortcode status", r.status_code)
    observe("300-char shortcode upstream calls", upstream.kinds())
    assert r.status_code >= 400


def test_upstream_404(client, upstream, observe):
    upstream.html = lambda acc, url: FakeResp(404, text="Not Found")
    r = client.get("/media", params={"shortcode": SC})
    observe("404 upstream calls", upstream.kinds())
    assert r.status_code == 502
    assert r.json()["detail"] == "fallback html not available"
    assert upstream.kinds() == ["web_api", "graphql", "html", "html"]


def test_rate_limit_rotates_and_cools_down(client, upstream, two_accounts, monkeypatch):
    def web_api(acc, url):
        if acc == "fixture_acc_one":
            return FakeResp(429, {"message": "Please wait a few minutes before you try again.", "status": "fail"})
        return FakeResp(200, {"items": [web_item(SC)]})
    upstream.web_api = web_api

    r = client.get("/media", params={"shortcode": SC})
    assert r.status_code == 200
    assert [(k, a) for k, a, _ in upstream.calls] == [("web_api", "fixture_acc_one"), ("web_api", "fixture_acc_two")]
    one, two = [l for _, l in downloader._ALL_ACCOUNTS]
    assert downloader._is_cooling_down(one) and not downloader._is_cooling_down(two)

    # while cooling down, the limited account is not contacted at all
    upstream.calls.clear()
    for _ in range(4):
        assert client.get("/media", params={"shortcode": SC}).status_code == 200
    assert upstream.count(acc="fixture_acc_one") == 0 and upstream.count(acc="fixture_acc_two") == 4

    # cooldown expiry puts it back into rotation
    downloader._account_cooldown_until[id(one)] = time.time() - 1
    upstream.calls.clear()
    for _ in range(2):
        client.get("/media", params={"shortcode": SC})
    assert upstream.count(acc="fixture_acc_one") >= 1


def test_all_accounts_rate_limited_is_429(client, upstream, two_accounts):
    upstream.web_api = lambda acc, url: FakeResp(
        429, {"message": "Please wait a few minutes before you try again.", "status": "fail"})
    r = client.get("/media", params={"shortcode": SC})
    assert r.status_code == 429
    assert "wait a few minutes" in r.json()["detail"]
    assert upstream.kinds() == ["web_api", "web_api"]  # one per account, no GraphQL/HTML
    assert all(downloader._is_cooling_down(l) for _, l in downloader._ALL_ACCOUNTS)


@pytest.mark.parametrize("status,message", [
    (400, "login_required"), (400, "checkpoint_required"), (401, "unauthorized"), (403, "login_required"),
])
def test_blocked_session_status_mapping_observed(client, upstream, two_accounts, observe, status, message):
    upstream.web_api = lambda acc, url: FakeResp(status, {"message": message, "status": "fail"})
    r = client.get("/media", params={"shortcode": SC})
    observe(f"upstream {status} {message} -> service status", r.status_code)
    assert r.status_code in (429, 502)
    assert upstream.kinds() == ["web_api", "web_api"]  # rotated through both accounts
    assert all(downloader._is_cooling_down(l) for _, l in downloader._ALL_ACCOUNTS)


def test_timeout_everywhere(client, upstream, two_accounts, observe, monkeypatch):
    """Stubbed timeouts return instantly, so elapsed time here is only the service's own sleep."""
    import random
    monkeypatch.setattr(downloader.random, "uniform", random.Random(7).uniform)

    def boom(acc, url):
        raise requests.Timeout("HTTPSConnectionPool(host='www.instagram.com', port=443): Read timed out. (read timeout=20)")
    upstream.web_api = upstream.html = upstream.oembed = boom

    def gql(acc, sc):
        raise instaloader.exceptions.ConnectionException("JSON Query to graphql/query: Read timed out.")
    upstream.graphql = gql

    t0 = time.monotonic()
    r = client.get("/media", params={"shortcode": SC})
    elapsed = time.monotonic() - t0
    observe("timeout: status", r.status_code)
    observe("timeout: upstream calls", upstream.kinds())
    observe("timeout: elapsed_s with instant stubs", round(elapsed, 2))
    assert r.status_code == 502
    assert r.json()["detail"] == "fallback html not available"
    # a timeout is not treated as a per-account block: only the first account is used
    assert upstream.kinds() == ["web_api", "graphql", "html", "html"]
    assert 0.8 <= elapsed < 3.0
    assert not any(downloader._is_cooling_down(l) for _, l in downloader._ALL_ACCOUNTS)


class _Silent(Exception):
    """An exception whose str() is empty, like instaloader's PostChangedException()."""


FAILURES = {
    "404-everywhere": dict(html=lambda acc, url: FakeResp(404, text="")),
    "login-wall-html": dict(),
    "web-api-html-shell": dict(web_api=lambda acc, url: FakeResp(200, text="<html></html>")),
    "web-api-empty-items": dict(web_api=lambda acc, url: FakeResp(200, {"items": []})),
    "web-api-item-without-urls": dict(web_api=lambda acc, url: FakeResp(200, {"items": [{"media_type": 1}]})),
    "redirect-to-login": dict(web_api=lambda acc, url: FakeResp(302, headers={"Location": "/accounts/login/"})),
    "html-500": dict(html=lambda acc, url: FakeResp(500, text="")),
}


@pytest.mark.parametrize("name", sorted(FAILURES))
def test_all_strategies_fail_is_an_error(client, upstream, name):
    for attr, handler in FAILURES[name].items():
        setattr(upstream, attr, handler)
    r = client.get("/media", params={"shortcode": SC})
    assert r.status_code in (429, 502), r.text
    assert r.json().get("detail")


@pytest.mark.regression
@pytest.mark.parametrize("exc", [instaloader.exceptions.PostChangedException(), AssertionError(), _Silent()],
                         ids=["PostChangedException", "AssertionError", "empty-str"])
def test_failure_with_empty_exception_message_is_not_200(client, upstream, exc):
    """GraphQL raises an exception whose message is empty, the HTML page has no
    media: the request failed, so the answer must not be 200."""
    def gql(acc, sc):
        raise exc
    upstream.graphql = gql
    upstream.html = lambda acc, url: FakeResp(200, text=LOGIN_WALL_HTML)
    r = client.get("/media", params={"shortcode": SC})
    assert r.status_code == 502, f"got {r.status_code} {r.text}"
    assert r.json()["detail"]
    assert "_attempts" not in r.text
