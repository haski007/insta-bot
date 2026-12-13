# Instagram session (optional)

**Quickest refresh (Mac + Chrome):** log in at instagram.com in Chrome as the account, then

```bash
scripts/refresh_instagram_session.sh <username> root@<vps>   # SSH_OPTS="-i key" if needed
```

It picks the matching Chrome login, checks it can read a post, uploads `secrets/session[_N].json`
and restarts instloader. Close the tab afterwards without logging out.

**Automatic (often fails on VPS):** instloader tries password login with `.env` credentials. Instagram frequently blocks this with `Unexpected null login result` — use manual import below instead.

**Recommended on VPS:** export session on your PC, then copy here:

```bash
pip3 install instaloader browser-cookie3
# log into instagram.com in Chrome first, then:
export INSTAGRAM_USERNAME=your_user
python3 scripts/export_instagram_session.py --browser chrome
scp session.json user@vps:~/projects/insta-bot/secrets/session.json
docker compose up -d instloader
```

Password-only login often fails (`no sessionid`) — use `--browser chrome` or `INSTAGRAM_SESSIONID`.

**Or** set `INSTAGRAM_SESSIONID` in `.env` (cookie value from browser DevTools → Application → Cookies → sessionid).

**Manual import:** copy a valid Instaloader session file here as `session.json` (pickle from `save_session_to_file`).

Do **not** bind-mount `./session.json` at the project root — Docker may create a **directory** instead of a file.

Backup session from the running container:

```bash
docker cp insta-bot-instloader-1:/data/session.json ./secrets/session.json
```

## Multiple accounts (rotation / failover)

You can configure additional Instagram accounts with numeric suffixes in `.env`; instloader rotates requests across every account with a valid session and automatically retries on another account when one gets rate-limited or challenged (`login_required`, `checkpoint_required`, `429`, `403`, ...):

```bash
INSTAGRAM_USERNAME_2="second_account"
INSTAGRAM_PASSWORD_2="..."
INSTAGRAM_PROXY_2="http://user:pass@isp.decodo.com:10002"   # recommended: a different IP per account
# INSTAGRAM_SESSIONID_2="..."           # optional, same as account 1
# INSTAGRAM_SESSION_FILE_2="/data/session_2.json"  # default shown

INSTAGRAM_USERNAME_3="third_account"
# ...up to INSTAGRAM_USERNAME_10
```

If logs show `checkpoint_required`, open Instagram in the app/browser for that account, complete the security challenge, then re-export a fresh session (`secrets/session.json` / `session_2.json`) and restart instloader. A session that still has a valid `sessionid` cookie can be checkpointed — `logged_in=True` does not mean the account is usable.

If `INSTAGRAM_PROXY_N` is not set, that account falls back to the shared `INSTAGRAM_PROXY` — fine for testing, but running multiple accounts through the same IP makes them easier to correlate/ban together, so a dedicated proxy per account is recommended for real use.

Export/import a session per extra account the same way as account 1, just point `SESSION_OUT` and the host import path at that account's suffix:

```bash
export INSTAGRAM_USERNAME=second_account
SESSION_OUT=session_2.json python3 scripts/export_instagram_session.py --browser chrome
scp session_2.json user@vps:~/projects/insta-bot/secrets/session_2.json
```

Startup logs report the validity of every configured account; the service only refuses to start if **none** of them have a usable session.

# YouTube cookies (for Shorts)

YouTube answers `Sign in to confirm you're not a bot` to VPS/datacenter IPs. yt-dlp needs cookies from a logged-in browser (use a throwaway Google account — it can get flagged):

1. Install a cookies.txt exporter extension (e.g. "Get cookies.txt LOCALLY"), open youtube.com in a **private window**, log in, export cookies for `youtube.com`, then close the private window without logging out (so the session isn't rotated).
2. Copy the file here as `youtube_cookies.txt` (Netscape format):

```bash
scp youtube_cookies.txt user@vps:~/projects/insta-bot/secrets/youtube_cookies.txt
```

The file is read on every request, so no restart is needed when you replace it. Optional `YTDLP_PROXY` in `.env` routes yt-dlp through a proxy (a residential IP may work without cookies). Override the path with `YTDLP_COOKIES_FILE`.

# Facebook cookies (for age-restricted videos)

Facebook shows 18+ reels/videos only to logged-in users; without cookies yt-dlp fails with `This video is age-restricted and requires authentication`. Export cookies for `facebook.com` the same way as for YouTube (a throwaway account is safer) and put them here as `facebook_cookies.txt`:

```bash
scp facebook_cookies.txt user@vps:~/projects/insta-bot/secrets/facebook_cookies.txt
```

Read on every request, no restart needed. Override the path with `FACEBOOK_COOKIES_FILE`. Public Facebook videos work without it.
