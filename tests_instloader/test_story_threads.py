"""Scenario B: GET /story, plus GET /threads."""
import json

import instaloader
import pytest
import requests

from conftest import FakeResp, web_item

MID = "3141592653589793238"


def test_story_non_numeric_id(client, upstream, observe):
    for bad in ["abc", "12a", "", "-5", "1.5"]:
        r = client.get("/story", params={"media_id": bad, "username": "someone"})
        observe(f"media_id={bad!r} status", r.status_code)
        assert r.status_code == 502
        assert "invalid story media_id" in r.json()["detail"]
    assert upstream.calls == []


def test_story_non_numeric_id_with_status_digits_observed(client, upstream, observe):
    """The error text echoes the input and the status mapping is a substring match."""
    r = client.get("/story", params={"media_id": "x429"})
    observe("media_id='x429' status", r.status_code)
    assert r.status_code in (429, 502)
    assert upstream.calls == []


def test_story_expired(client, upstream):
    r = client.get("/story", params={"media_id": MID, "username": "someone"})
    assert r.status_code == 502
    assert r.json()["detail"] == "Fetching Post metadata failed."
    assert upstream.kinds() == ["web_api", "story_item"]


def test_story_success(client, upstream):
    item = web_item(MID, video=True)
    del item["user"]
    upstream.web_api = lambda acc, url: FakeResp(200, {"items": [item]})
    r = client.get("/story", params={"media_id": MID, "username": "@someone"})
    assert r.status_code == 200
    body = r.json()
    assert body["owner"] == "someone" and body["is_video"] and body["video_url"]
    assert upstream.kinds() == ["web_api"]
    assert upstream.calls[0][2].endswith(f"/api/v1/media/{MID}/info/")


def test_story_rate_limited_rotates(client, upstream, two_accounts):
    def web_api(acc, url):
        if acc == "fixture_acc_one":
            return FakeResp(403, {"message": "login_required", "status": "fail"})
        return FakeResp(200, {"items": [web_item(MID)]})
    upstream.web_api = web_api
    r = client.get("/story", params={"media_id": MID})
    assert r.status_code == 200
    assert [a for _, a, _ in upstream.calls] == ["fixture_acc_one", "fixture_acc_two"]


@pytest.mark.regression
def test_story_failure_with_empty_exception_message_is_not_200(client, upstream):
    def story_item(acc, mediaid):
        raise AssertionError()
    upstream.story_item = story_item
    r = client.get("/story", params={"media_id": MID})
    assert r.status_code == 502, f"got {r.status_code} {r.text}"
    assert r.json()["detail"]
    assert "_attempts" not in r.text


def _threads_page(code, media=True):
    item = web_item(code, video=True) if media else {"code": code, "media_type": 19,
                                                     "caption": {"text": "text only"}, "user": {"username": "th_owner"}}
    blob = {"require": [["x", {"data": {"thread_items": [{"post": item}]}}]]}
    return f'<html><script type="application/json" data-sjs>{json.dumps(blob)}</script></html>'


def test_threads_success(client, upstream):
    url = "https://www.threads.net/@th_owner/post/Dabc123"
    upstream.threads = lambda acc, u: FakeResp(200, text=_threads_page("Dabc123"))
    r = client.get("/threads", params={"url": url})
    assert r.status_code == 200
    assert r.json()["shortcode"] == "Dabc123" and r.json()["video_url"]
    assert upstream.kinds() == ["threads"]


def test_threads_share_link_resolves_through_final_url(client, upstream):
    upstream.threads = lambda acc, u: FakeResp(
        200, text=_threads_page("Dabc123"), url="https://www.threads.net/@th_owner/post/Dabc123")
    r = client.get("/threads", params={"url": "https://www.threads.net/share/xyz"})
    assert r.status_code == 200 and r.json()["shortcode"] == "Dabc123"


def test_threads_text_only_post(client, upstream):
    upstream.threads = lambda acc, u: FakeResp(200, text=_threads_page("Dabc123", media=False))
    r = client.get("/threads", params={"url": "https://www.threads.net/@th_owner/post/Dabc123"})
    assert r.status_code == 200
    assert r.json()["media"] == [] and r.json()["caption"] == "text only"


@pytest.mark.parametrize("name,handler,detail", [
    ("http-404", lambda acc, u: FakeResp(404, text=""), "threads http 404"),
    ("no-post-code", lambda acc, u: FakeResp(200, text="<html></html>"), "could not resolve threads post code"),
    ("geo-blocked", lambda acc, u: FakeResp(200, text="GeoBlocked", url="https://www.threads.net/@a/post/Dabc123"),
     "geo-blocked"),
])
def test_threads_failures_are_502(client, upstream, name, handler, detail):
    upstream.threads = handler
    r = client.get("/threads", params={"url": "https://www.threads.net/share/xyz"})
    assert r.status_code == 502 and detail in r.json()["detail"]


def test_threads_timeout_is_502(client, upstream):
    def boom(acc, u):
        raise requests.Timeout("read timed out")
    upstream.threads = boom
    r = client.get("/threads", params={"url": "https://www.threads.net/@a/post/Dabc123"})
    assert r.status_code == 502


def test_threads_fetches_any_url_observed(client, upstream, observe):
    """No host allow-list in the Python layer: the URL is fetched as given."""
    r = client.get("/threads", params={"url": "http://203.0.113.7/internal"})
    observe("threads arbitrary host: upstream fetch attempted", upstream.calls)
    assert r.status_code == 502
