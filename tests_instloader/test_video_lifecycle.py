"""Scenario C (in-process part): /video workdir lifecycle through TestClient."""
import errno
import os
import shutil

import pytest

import instloader.social as social
from conftest import tree_bytes, wait_until, workdirs


def leftovers(tmp):
    return len(workdirs(tmp)), tree_bytes(tmp)


def test_success_removes_workdir(client, fake_ydl, bench_tmp):
    r = client.get("/video", params={"url": "stub://ok/?size=65536&title=Привіт"})
    assert r.status_code == 200
    assert r.headers["content-type"] == "video/mp4"
    assert r.headers["x-video-title"] == "%D0%9F%D1%80%D0%B8%D0%B2%D1%96%D1%82"
    assert r.content == b"\x5a" * 65536
    assert wait_until(lambda: leftovers(bench_tmp) == (0, 0))
    assert fake_ydl.opts_seen[0]["max_filesize"] == 50 * 1024 * 1024
    assert fake_ydl.opts_seen[0]["socket_timeout"] == 20


def test_playlist_result_uses_first_entry(client, fake_ydl, bench_tmp):
    r = client.get("/video", params={"url": "stub://playlist/?size=1024&title=first"})
    assert r.status_code == 200 and r.headers["x-video-title"] == "first"
    assert wait_until(lambda: leftovers(bench_tmp) == (0, 0))


def test_download_error_is_502_and_cleans(client, fake_ydl, bench_tmp):
    r = client.get("/video", params={"url": "stub://dlerror/?size=4096"})
    assert r.status_code == 502 and "stub download error" in r.json()["detail"]
    assert leftovers(bench_tmp) == (0, 0)


def test_generic_exception_is_500_and_cleans(client, fake_ydl, bench_tmp):
    r = client.get("/video", params={"url": "stub://boom/?size=4096"})
    assert r.status_code == 500
    assert leftovers(bench_tmp) == (0, 0)


def test_enospc_during_download_cleans(client, fake_ydl, bench_tmp):
    r = client.get("/video", params={"url": "stub://enospc/?size=4096"})
    assert r.status_code == 500
    assert leftovers(bench_tmp) == (0, 0)


def test_enospc_during_cookie_copy_cleans(client, fake_ydl, bench_tmp, monkeypatch):
    cookies = os.path.join(os.path.dirname(bench_tmp), "cookies_fixture.txt")
    with open(cookies, "w") as f:
        f.write("# Netscape HTTP Cookie File\n")
    monkeypatch.setattr(social, "YTDLP_COOKIES_FILE", cookies)

    def no_space(src, dst):
        open(dst, "w").close()  # the partial file a real ENOSPC leaves behind
        raise OSError(errno.ENOSPC, "No space left on device")
    monkeypatch.setattr(social.shutil, "copyfile", no_space)
    r = client.get("/video", params={"url": "stub://ok/"})
    assert r.status_code == 500
    assert fake_ydl.events == []  # never reached yt-dlp
    assert leftovers(bench_tmp) == (0, 0)


def test_enospc_creating_workdir_is_500(client, fake_ydl, bench_tmp, monkeypatch):
    import instloader.server as server

    def no_space(*a, **k):
        raise OSError(errno.ENOSPC, "No space left on device")
    monkeypatch.setattr(server.tempfile, "mkdtemp", no_space)
    r = client.get("/video", params={"url": "stub://ok/"})
    assert r.status_code == 500
    assert leftovers(bench_tmp) == (0, 0)


def test_cookie_file_is_copied_into_workdir_and_removed(client, fake_ydl, bench_tmp, monkeypatch):
    cookies = os.path.join(os.path.dirname(bench_tmp), "cookies_fixture.txt")
    with open(cookies, "w") as f:
        f.write("# Netscape HTTP Cookie File\n")
    monkeypatch.setattr(social, "YTDLP_COOKIES_FILE", cookies)
    r = client.get("/video", params={"url": "stub://ok/?size=10"})
    assert r.status_code == 200
    assert fake_ydl.opts_seen[0]["cookiefile"].startswith(bench_tmp)
    assert wait_until(lambda: leftovers(bench_tmp) == (0, 0))
    assert os.path.exists(cookies)


def test_too_large_skipped_by_ytdlp_is_502(client, fake_ydl, bench_tmp):
    """yt-dlp skips a format above max_filesize and writes nothing."""
    r = client.get("/video", params={"url": "stub://skip/"})
    assert r.status_code == 502
    assert "probably larger than 50MB" in r.json()["detail"]
    assert leftovers(bench_tmp) == (0, 0)


def test_file_above_limit_is_served_whole_observed(client, fake_ydl, bench_tmp, monkeypatch, observe):
    """The limit is only passed to yt-dlp; the service does not re-check the produced file."""
    monkeypatch.setattr(social, "TELEGRAM_MAX_BYTES", 1024)
    r = client.get("/video", params={"url": "stub://ok/?size=4096"})
    assert fake_ydl.opts_seen[0]["max_filesize"] == 1024
    observe("limit=1024, produced file=4096 -> status", r.status_code)
    observe("limit=1024, produced file=4096 -> body bytes", len(r.content))
    assert r.status_code == 200 and len(r.content) == 4096
    assert wait_until(lambda: leftovers(bench_tmp) == (0, 0))


def test_invalid_max_height_creates_no_workdir(client, fake_ydl, bench_tmp):
    assert client.get("/video", params={"url": "stub://ok/", "max_height": 10}).status_code == 422
    assert client.get("/video").status_code == 422
    assert fake_ydl.events == [] and leftovers(bench_tmp) == (0, 0)


def test_fifty_sequential_requests_leave_nothing(client, fake_ydl, bench_tmp):
    urls = ["stub://ok/?size=2048", "stub://dlerror/", "stub://boom/", "stub://enospc/", "stub://skip/"]
    statuses = [client.get("/video", params={"url": urls[i % 5]}).status_code for i in range(50)]
    assert statuses == [200, 502, 500, 500, 502] * 10
    assert wait_until(lambda: leftovers(bench_tmp) == (0, 0))
