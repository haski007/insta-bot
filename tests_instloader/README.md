# instloader offline tests

Everything runs offline: outbound sockets and DNS are blocked (`netguard.py`; a blocked
attempt fails the test), Instagram / Threads / yt-dlp are stubbed, temp files live in a
system temp directory that is removed afterwards. Nothing is written into the repository.

    scripts/test_instloader.sh                  # all tests (about 40 s)
    scripts/test_instloader.sh -m regression    # only the tests tied to fixes
    scripts/test_instloader.sh --sim --run 1    # 100 /video cycles with interruptions, kill and restart; exits 1 on a leak

The first run creates `.venv-instloader-test` with the versions pinned in `requirements.txt`
(this step needs PyPI); `INSTLOADER_TEST_VENV=<dir>` points at an existing virtualenv.

Useful variables:

| variable | effect |
|---|---|
| `BENCH_TARGET=<dir>/instloader` | test another copy of the package, e.g. a worktree of an older commit |
| `BENCH_RESULTS=<dir>` | keep `observed_<target>.txt` (facts that are measured, not asserted) and simulation reports |
| `BENCH_WORK=<dir>` | scratch directory to use (and keep) instead of a fresh temp dir |

Proving a regression test against the code before the fix:

    git worktree add --detach /tmp/insta-bot-base c1535b0
    BENCH_TARGET=/tmp/insta-bot-base/instloader scripts/test_instloader.sh -m regression   # 11 failed
    scripts/test_instloader.sh -m regression                                                # 11 passed

Simulation, three runs per version, then medians:

    for n in 1 2 3; do
      scripts/test_instloader.sh --sim --run $n --out-dir /tmp/sim
      scripts/test_instloader.sh --sim --run $n --out-dir /tmp/sim --label base_ --target /tmp/insta-bot-base/instloader
    done
    .venv-instloader-test/bin/python tests_instloader/sim_summary.py /tmp/sim

Files:

| file | what |
|---|---|
| `conftest.py` | network guard, per-test TMPDIR, `Upstream` stub (requests / Post.from_shortcode / StoryItem.from_mediaid), `BenchServer` (real uvicorn subprocess) |
| `netguard.py` | blocks non-loopback `connect` / `getaddrinfo` |
| `ydl_stub.py` | `FakeYDL`, driven by `stub://ok|dlerror|boom|enospc|skip|playlist/?size=&delay=&sparse=` |
| `bench_server.py` | runs `instloader.server:app` under uvicorn on 127.0.0.1 with `FakeYDL` |
| `test_media.py` | `/media`: success, malformed shortcode, 404, rate limit and account rotation, timeout, all strategies fail |
| `test_story_threads.py` | `/story` and `/threads` |
| `test_video_lifecycle.py` | `/video` work directory lifecycle in-process (errors, no space left, size limit) |
| `test_video_real_server.py` | real HTTP: disconnect before and during the body, stalled client, SIGKILL and restart, descriptors and threads |
| `test_real_ytdlp_loopback.py` | real yt-dlp against a loopback file server: what `max_filesize` does |
| `test_concurrency.py` | identical simultaneous requests, rotation counter, 20 mixed requests |
| `test_upstream_retry_loopback.py` | what the production retry adapter does on a hanging or 429 upstream |
| `sim_cycles.py`, `sim_summary.py` | the simulation and its summary |

Tests named `*_observed` record behaviour without judging it.

Not covered here: real Instagram / Threads / YouTube responses, real sessions, the Docker
image, ffmpeg, Linux (written and run on macOS); "no space left" is fault-injected.

`instloader/test_downloader.py` inside the package calls the real Instagram. Do not collect
it: run `pytest tests_instloader` (what the script does), not bare `pytest`.
