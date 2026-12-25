"""Run the real `instloader.server:app` under uvicorn on 127.0.0.1 with yt-dlp
stubbed (ydl_stub.FakeYDL) and outbound network blocked.

Usage: python bench_server.py <dir containing the `instloader` package>
Prints "PORT=<n>" on stdout once the listening socket is bound.
"""
import os
import socket
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, sys.argv[1])

import netguard  # noqa: E402

netguard.install()

import uvicorn  # noqa: E402
from ydl_stub import FakeYDL  # noqa: E402
import instloader.downloader as downloader  # noqa: E402
import instloader.social as social  # noqa: E402
from instloader.server import app  # noqa: E402

social.YoutubeDL = FakeYDL
# Keep the session-import probe inside the bench dir instead of /secrets.
_probe = os.path.join(os.environ["TMPDIR"], "no-secrets")
downloader.HOST_SESSION_IMPORT = os.path.join(_probe, "session.json")
downloader._host_session_import_path = lambda suffix: os.path.join(_probe, f"session{suffix}.json")
social.YTDLP_COOKIES_FILE = os.path.join(_probe, "youtube_cookies.txt")
social.FACEBOOK_COOKIES_FILE = os.path.join(_probe, "facebook_cookies.txt")

sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
sock.bind(("127.0.0.1", 0))
print(f"PORT={sock.getsockname()[1]}", flush=True)
# Nobody reads the pipe after the port line; send the access log to the log file
# (stderr) so a long run cannot block on a full pipe.
os.dup2(sys.stderr.fileno(), sys.stdout.fileno())

# Same defaults as `uvicorn instloader.server:app` (loop/http = auto).
uvicorn.Server(uvicorn.Config(app, log_level="info")).run(sockets=[sock])
