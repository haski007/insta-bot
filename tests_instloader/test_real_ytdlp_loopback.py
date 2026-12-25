"""The real yt-dlp (no stub) driven by the service's `download_video` against a loopback
HTTP server serving a few KB of bytes as video/mp4. Checks what `max_filesize` really does."""
import http.server
import os
import threading

import pytest

import instloader.social as social
from conftest import workdirs

PAYLOAD = b"\x00\x00\x00\x18ftypmp42" + b"\x11" * 20000


class _Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def _head(self, with_length):
        self.send_response(200)
        self.send_header("Content-Type", "video/mp4")
        if with_length:
            self.send_header("Content-Length", str(len(PAYLOAD)))
        else:
            self.send_header("Transfer-Encoding", "chunked")
        self.end_headers()

    def do_HEAD(self):
        self.server.hits.append(("HEAD", self.path))
        self._head("nolength" not in self.path)

    def do_GET(self):
        self.server.hits.append(("GET", self.path))
        with_length = "nolength" not in self.path
        self._head(with_length)
        if with_length:
            self.wfile.write(PAYLOAD)
        else:
            self.wfile.write(b"%x\r\n" % len(PAYLOAD) + PAYLOAD + b"\r\n0\r\n\r\n")

    def log_message(self, *a):
        pass


@pytest.fixture
def media_server():
    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _Handler)
    srv.daemon_threads = True
    srv.hits = []
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    yield srv
    srv.shutdown()
    srv.server_close()


def _workdir(bench_tmp):
    d = os.path.join(bench_tmp, "ytdlp-manual")
    os.makedirs(d)
    return d


def test_real_ytdlp_downloads_small_file(media_server, bench_tmp):
    url = f"http://127.0.0.1:{media_server.server_address[1]}/clip.mp4"
    result = social.download_video(url, 720, _workdir(bench_tmp))
    assert os.path.getsize(result["path"]) == len(PAYLOAD)
    assert result["title"] == "clip"


def test_real_ytdlp_skips_file_above_limit_when_length_is_known(media_server, bench_tmp, monkeypatch, observe):
    monkeypatch.setattr(social, "TELEGRAM_MAX_BYTES", 1024)
    url = f"http://127.0.0.1:{media_server.server_address[1]}/clip.mp4"
    wd = _workdir(bench_tmp)
    with pytest.raises(social.VideoDownloadError) as ei:
        social.download_video(url, 720, wd)
    observe("real yt-dlp, Content-Length > limit", str(ei.value))
    observe("real yt-dlp, Content-Length > limit: files left in workdir", sorted(os.listdir(wd)))
    assert "no file downloaded" in str(ei.value)


def test_real_ytdlp_ignores_limit_when_length_is_unknown_observed(media_server, bench_tmp, monkeypatch, observe):
    monkeypatch.setattr(social, "TELEGRAM_MAX_BYTES", 1024)
    url = f"http://127.0.0.1:{media_server.server_address[1]}/nolength.mp4"
    wd = _workdir(bench_tmp)
    try:
        result = social.download_video(url, 720, wd)
        size = os.path.getsize(result["path"])
        observe("real yt-dlp, no Content-Length, limit=1024 -> bytes returned", size)
        assert size == len(PAYLOAD)
    except social.VideoDownloadError as e:
        observe("real yt-dlp, no Content-Length, limit=1024 -> error", str(e))
