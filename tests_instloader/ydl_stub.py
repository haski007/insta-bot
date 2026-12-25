"""Stand-in for yt_dlp.YoutubeDL, driven by the request URL.

  stub://ok/?size=65536&delay=0.2&sparse=0&title=T   write video.mp4, return info
  stub://dlerror/?size=N      write video.mp4.part, raise yt_dlp DownloadError
  stub://boom/?size=N         write video.mp4.part, raise RuntimeError
  stub://enospc/?size=N       write video.mp4.part, raise OSError(ENOSPC)
  stub://skip/                write nothing (what yt-dlp does on max_filesize)
  stub://playlist/?size=N     like ok, but wrapped as a playlist result
Events ("start"/"done"/"fail" + url) go to FakeYDL.events and, when the env
var BENCH_EVENTS is set, are appended to that file.
"""
import errno
import os
import threading
import time
from urllib.parse import parse_qs, urlparse

from yt_dlp.utils import DownloadError


class FakeYDL:
    events: list[tuple[str, str]] = []
    opts_seen: list[dict] = []
    _lock = threading.Lock()

    def __init__(self, opts):
        self.opts = opts
        with FakeYDL._lock:
            FakeYDL.opts_seen.append(dict(opts))

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False

    @classmethod
    def _event(cls, kind, url):
        with cls._lock:
            cls.events.append((kind, url))
            path = os.environ.get("BENCH_EVENTS")
            if path:
                with open(path, "a") as f:
                    f.write(f"{kind} {url}\n")

    @staticmethod
    def _write(path, size, sparse):
        with open(path, "wb") as f:
            if sparse:
                f.truncate(size)
            else:
                f.write(b"\x5a" * size)

    def extract_info(self, url, download=True):
        u = urlparse(url)
        q = {k: v[0] for k, v in parse_qs(u.query).items()}
        mode = u.netloc
        size = int(q.get("size", 65536))
        delay = float(q.get("delay", 0))
        sparse = q.get("sparse") == "1"
        workdir = os.path.dirname(self.opts["outtmpl"])
        final = os.path.join(workdir, "video.mp4")
        part = final + ".part"
        self._event("start", url)
        if mode == "skip":
            self._event("done", url)
            return {"title": q.get("title", "skipped")}
        try:
            self._write(part, min(size, 65536) if mode != "ok" else size, sparse)
            if delay:
                time.sleep(delay)
            if mode == "dlerror":
                raise DownloadError("ERROR: stub download error")
            if mode == "boom":
                raise RuntimeError("stub boom")
            if mode == "enospc":
                raise OSError(errno.ENOSPC, "No space left on device")
        except BaseException:
            self._event("fail", url)
            raise
        if mode == "playlist":
            self._write(part, size, sparse)
        os.replace(part, final)
        self._event("done", url)
        info = {"title": q.get("title", "stub title"), "description": q.get("desc", "stub description")}
        if mode == "playlist":
            return {"_type": "playlist", "entries": [None, info]}
        return info
