#!/usr/bin/env bash
# Refresh one Instagram account's session for instloader, from a Chrome login on this Mac.
#
#   1. In Chrome (any profile) open https://www.instagram.com/ and log in as the account.
#   2. scripts/refresh_instagram_session.sh <username> <ssh-target>
#      e.g. scripts/refresh_instagram_session.sh vkuzikyv root@my-vps
#   3. Close the tab. Do NOT press "Log out" there: that kills the exported session too.
#
# The script finds the Chrome profile logged in as that account (matched by the
# account id stored in the server's current session file), checks the session can
# read a post the way the bot does, copies it to secrets/session[_N].json on the
# server and restarts instloader. macOS asks once for Keychain access to
# "Chrome Safe Storage": that is Chrome's cookie key, allow it.
#
# Env: SSH_OPTS (extra ssh/scp options), INSTA_BOT_DIR (default ~/projects/insta-bot),
#      CHECK_SHORTCODE (public post used for the check).
set -euo pipefail

USERNAME="${1:?usage: $0 <instagram username> <ssh-target>}"
TARGET="${2:?usage: $0 <instagram username> <ssh-target>}"
DIR="${INSTA_BOT_DIR:-~/projects/insta-bot}"
CHECK_SHORTCODE="${CHECK_SHORTCODE:-DgyRZxLNkwR}"
# shellcheck disable=SC2206
SSH_ARGS=(${SSH_OPTS:-})

command -v uv >/dev/null || { echo "Need uv: brew install uv" >&2; exit 1; }

# Which account slot (session.json / session_2.json / ...) and which account id.
# (Heredoc at top level: macOS bash 3.2 cannot parse one inside $(...).)
read -r -d '' SLOT_PY <<'PY' || true
import pickle, re, sys
user = sys.argv[1]
suffix = None
for line in open(".env"):
    m = re.match(r'\s*INSTAGRAM_USERNAME(_\d+)?\s*=\s*["\']?([^"\'\s#]+)', line)
    if m and m.group(2) == user:
        suffix = m.group(1) or ""
if suffix is None:
    sys.exit(f"{user} is not configured in .env (INSTAGRAM_USERNAME[_N])")
uid = "-"
try:
    uid = pickle.load(open(f"secrets/session{suffix}.json", "rb")).get("ds_user_id") or "-"
except Exception:
    pass
print(suffix or "-", uid)
PY
SLOT="$(ssh ${SSH_ARGS[@]+"${SSH_ARGS[@]}"} "$TARGET" "cd $DIR && python3 - '$USERNAME'" <<<"$SLOT_PY")"
read -r SUFFIX EXPECTED_ID <<<"$SLOT"
[ "$SUFFIX" = "-" ] && SUFFIX=""
OUT_NAME="session${SUFFIX}.json"
echo "Account $USERNAME -> secrets/$OUT_NAME (expected id: $EXPECTED_ID)"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
OUT="$WORK/$OUT_NAME"

uv run -q --no-project --python 3.12 --with browser-cookie3 --with requests \
  python - "$USERNAME" "$EXPECTED_ID" "$OUT" "$CHECK_SHORTCODE" <<'PY'
import glob, os, pickle, sys
import browser_cookie3, requests

user, expected_id, out, shortcode = sys.argv[1:5]
root = os.path.expanduser("~/Library/Application Support/Google/Chrome")
files = sorted(set(glob.glob(f"{root}/*/Network/Cookies") + glob.glob(f"{root}/*/Cookies")))
found = {}
for f in files:
    try:
        jar = browser_cookie3.chrome(cookie_file=f, domain_name="instagram.com")
    except Exception as e:
        print(f"  skip {f.split('/')[-3] if '/Network/' in f else f.split('/')[-2]}: {e}")
        continue
    cookies = {c.name: c.value for c in jar}
    if len(cookies.get("sessionid", "")) >= 20 and cookies.get("ds_user_id"):
        found[cookies["ds_user_id"]] = cookies

if not found:
    sys.exit("No Instagram login found in Chrome. Log in at https://www.instagram.com/ and run again.")
if expected_id != "-":
    cookies = found.get(expected_id)
    if cookies is None:
        sys.exit(f"Chrome is logged in to Instagram, but not as {user} (account ids found: "
                 f"{', '.join(found)}; need {expected_id}). Switch to {user} in Chrome and run again.")
elif len(found) == 1:
    cookies = next(iter(found.values()))
else:
    sys.exit("Several Instagram logins in Chrome and no old session to tell which is "
             f"{user}: leave only {user} logged in and run again.")

# Same request the bot makes (instloader _fetch_via_web_api_mediaid).
alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
media_id = 0
for ch in shortcode:
    media_id = media_id * 64 + alphabet.index(ch)
s = requests.Session()
s.cookies.update(cookies)
r = s.get(f"https://www.instagram.com/api/v1/media/{media_id}/info/", allow_redirects=False, timeout=20, headers={
    "User-Agent": "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36",
    "X-IG-App-ID": "936619743392459", "Accept": "*/*", "Sec-Fetch-Site": "same-origin",
    "Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty", "X-Requested-With": "XMLHttpRequest",
    "X-CSRFToken": cookies.get("csrftoken", ""), "Referer": f"https://www.instagram.com/p/{shortcode}/"})
if "json" not in r.headers.get("content-type", "") or not r.json().get("items"):
    sys.exit(f"Session found but Instagram refused it (HTTP {r.status_code}, {r.headers.get('content-type')}). "
             "Open instagram.com in that Chrome profile, pass any security check, run again.")

session = {k: cookies.get(k, "") for k in ("csrftoken", "ds_user_id", "ig_did", "mid", "sessionid")}
session.update({"ig_cb": "1", "ig_pr": "1", "ig_vw": "1920", "s_network": ""})
with open(out, "wb") as fh:
    pickle.dump(session, fh)
print(f"Session OK (account id {cookies['ds_user_id']}): the test post was read.")
PY

ssh ${SSH_ARGS[@]+"${SSH_ARGS[@]}"} "$TARGET" "cd $DIR && cp -p secrets/$OUT_NAME secrets/$OUT_NAME.bak-\$(date +%Y%m%d%H%M) 2>/dev/null || true"
scp -q ${SSH_ARGS[@]+"${SSH_ARGS[@]}"} "$OUT" "$TARGET:$DIR/secrets/$OUT_NAME"
ssh ${SSH_ARGS[@]+"${SSH_ARGS[@]}"} "$TARGET" "cd $DIR && chmod 600 secrets/$OUT_NAME && docker compose restart instloader >/dev/null && sleep 8 && docker compose logs --since 30s instloader 2>&1 | grep -E \"Account '$USERNAME'|account\\(s\\) have a valid\" | tail -2"
echo "Done. Close the Instagram tab in Chrome without logging out."
