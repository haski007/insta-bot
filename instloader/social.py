import glob
import json
import logging
import os
import re
import shutil
from urllib.parse import urlparse

import requests
from yt_dlp import YoutubeDL
from yt_dlp.utils import DownloadError

from .downloader import _build_post_result, _parse_web_api_item

logger = logging.getLogger("uvicorn.error")

TELEGRAM_MAX_BYTES = 50 * 1024 * 1024

# Netscape-format cookies exported from a logged-in browser. YouTube answers
# "Sign in to confirm you're not a bot" to datacenter IPs without them.
YTDLP_COOKIES_FILE = os.getenv("YTDLP_COOKIES_FILE", "/secrets/youtube_cookies.txt")
# Facebook hides age-restricted (18+) videos from anonymous visitors, so those
# need cookies of a logged-in Facebook account.
FACEBOOK_COOKIES_FILE = os.getenv("FACEBOOK_COOKIES_FILE", "/secrets/facebook_cookies.txt")
_FACEBOOK_HOST_RE = re.compile(r"^(?:[\w-]+\.)*(?:facebook\.com|fb\.com|fb\.watch)$", re.IGNORECASE)
_AUTH_REQUIRED_MARKERS = ("age-restricted", "requires authentication", "login required", "log in to")

# Threads serves a JS-only shell to regular browsers; crawlers get the
# server-rendered page with the post JSON embedded.
THREADS_USER_AGENT = "Googlebot/2.1 (+http://www.google.com/bot.html)"
_THREADS_CODE_RE = re.compile(r"/post/([A-Za-z0-9_-]+)")
_JSON_SCRIPT_RE = re.compile(r'<script type="application/json"[^>]*>(.*?)</script>', re.DOTALL)


class VideoDownloadError(Exception):
    pass


def _is_facebook_url(url: str) -> bool:
    return bool(_FACEBOOK_HOST_RE.match(urlparse(url).hostname or ""))


def _cookies_file_for(url: str) -> str:
    return FACEBOOK_COOKIES_FILE if _is_facebook_url(url) else YTDLP_COOKIES_FILE


def download_video(url: str, max_height: int, workdir: str) -> dict:
    """Download one video via yt-dlp into workdir. Returns {"path", "title", "description"}."""
    opts = {
        "format": "bv*+ba/b",
        # Prefer H.264/AAC in mp4 so Telegram can play it inline.
        "format_sort": [f"res:{max_height}", "vcodec:h264", "acodec:aac", "ext:mp4:m4a"],
        "merge_output_format": "mp4",
        "outtmpl": os.path.join(workdir, "video.%(ext)s"),
        "playlist_items": "1",
        "max_filesize": TELEGRAM_MAX_BYTES,
        "socket_timeout": 20,
        "retries": 2,
        "quiet": True,
        "no_warnings": True,
        "noprogress": True,
    }
    proxy = (os.getenv("YTDLP_PROXY") or "").strip()
    if proxy:
        opts["proxy"] = proxy
    cookies_src = _cookies_file_for(url)
    has_cookies = os.path.isfile(cookies_src)
    if has_cookies:
        # yt-dlp writes the jar back on exit, and /secrets is mounted read-only.
        cookies = os.path.join(workdir, "cookies.txt")
        shutil.copyfile(cookies_src, cookies)
        opts["cookiefile"] = cookies

    try:
        with YoutubeDL(opts) as ydl:
            info = ydl.extract_info(url, download=True) or {}
    except DownloadError as e:
        msg = str(e)
        if not has_cookies and any(m in msg.lower() for m in _AUTH_REQUIRED_MARKERS):
            msg += f" (no cookies file at {cookies_src})"
        raise VideoDownloadError(msg) from e

    if info.get("_type") == "playlist":
        entries = [e for e in info.get("entries") or [] if e]
        info = entries[0] if entries else {}

    files = [f for f in glob.glob(os.path.join(workdir, "video.*")) if not f.endswith((".part", ".ytdl"))]
    if not files:
        raise VideoDownloadError("no file downloaded (video is probably larger than 50MB)")
    path = next((f for f in files if f.endswith(".mp4")), files[0])
    logger.info(f"yt-dlp downloaded {url} -> {os.path.getsize(path)} bytes")
    return {
        "path": path,
        "title": info.get("title") or "",
        "description": info.get("description") or "",
    }


def _iter_dicts(root):
    stack = [root]
    while stack:
        node = stack.pop()
        if isinstance(node, dict):
            yield node
            stack.extend(node.values())
        elif isinstance(node, list):
            stack.extend(node)


def _find_threads_item(html: str, code: str) -> dict | None:
    for m in _JSON_SCRIPT_RE.finditer(html):
        raw = m.group(1)
        if code not in raw or "media_type" not in raw:
            continue
        try:
            data = json.loads(raw)
        except ValueError:
            continue
        for node in _iter_dicts(data):
            if node.get("code") == code and "media_type" in node:
                return node
    return None


def get_threads_post(url: str) -> dict:
    """Fetch a Threads post (incl. /share/ links) and normalize it like an Instagram post."""
    resp = requests.get(
        url,
        headers={"User-Agent": THREADS_USER_AGENT, "Accept-Language": "en-US,en;q=0.9"},
        timeout=20,
    )
    logger.info(f"Threads GET {url} -> {resp.status_code} ({resp.url})")
    if resp.status_code != 200:
        raise RuntimeError(f"threads http {resp.status_code}")

    m = _THREADS_CODE_RE.search(resp.url) or _THREADS_CODE_RE.search(url)
    if not m:
        raise RuntimeError(f"could not resolve threads post code from {resp.url}")
    code = m.group(1)

    item = _find_threads_item(resp.text, code)
    if item is None:
        if "GeoBlocked" in resp.text:
            raise RuntimeError(f"threads post {code} is geo-blocked for this server")
        raise RuntimeError(f"threads post {code} not found in page")
    try:
        return _parse_web_api_item(item, label=code)
    except RuntimeError:
        caption_node = item.get("caption") or {}
        return _build_post_result(
            code,
            [],
            caption=caption_node.get("text", "") if isinstance(caption_node, dict) else "",
            owner=(item.get("user") or {}).get("username", ""),
        )
