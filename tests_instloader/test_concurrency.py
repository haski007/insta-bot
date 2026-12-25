"""Scenario D: concurrent requests."""
import threading
from concurrent.futures import ThreadPoolExecutor

import instloader.downloader as downloader
from conftest import FakeResp, wait_until, web_item, workdirs

SC = "Cfixture001"


def test_two_identical_media_requests_are_not_deduplicated(client, upstream, observe):
    """Both requests are inside the upstream call at the same time (barrier), i.e. no lock, no cache."""
    barrier = threading.Barrier(2, timeout=5)

    def web_api(acc, url):
        barrier.wait()
        return FakeResp(200, {"items": [web_item(SC)]})
    upstream.web_api = web_api
    with ThreadPoolExecutor(2) as pool:
        results = list(pool.map(lambda _: client.get("/media", params={"shortcode": SC}), range(2)))
    assert [r.status_code for r in results] == [200, 200]
    assert results[0].json() == results[1].json()
    observe("2 identical simultaneous /media -> upstream calls", upstream.kinds())
    assert upstream.kinds() == ["web_api", "web_api"]


def test_two_identical_requests_with_two_accounts_use_both(client, upstream, two_accounts):
    barrier = threading.Barrier(2, timeout=5)

    def web_api(acc, url):
        barrier.wait()
        return FakeResp(200, {"items": [web_item(SC)]})
    upstream.web_api = web_api
    with ThreadPoolExecutor(2) as pool:
        results = list(pool.map(lambda _: client.get("/media", params={"shortcode": SC}), range(2)))
    assert [r.status_code for r in results] == [200, 200]
    assert sorted(a for _, a, _ in upstream.calls) == ["fixture_acc_one", "fixture_acc_two"]


def test_rotation_counter_and_cooldown_under_threads(client, two_accounts):
    downloader.get_account_pool()
    one, two = [l for _, l in downloader._ALL_ACCOUNTS]
    firsts = []
    lock = threading.Lock()
    start = threading.Barrier(16, timeout=5)

    def worker(n):
        start.wait()
        for i in range(250):
            order = downloader._rotated_accounts()
            with lock:
                firsts.append(order[0])
            if i % 50 == 0:
                downloader._mark_rate_limited(one if n % 2 else two)
                downloader._account_cooldown_until.pop(id(one), None)
                downloader._account_cooldown_until.pop(id(two), None)

    threads = [threading.Thread(target=worker, args=(n,)) for n in range(16)]
    [t.start() for t in threads]
    [t.join(20) for t in threads]
    assert not any(t.is_alive() for t in threads)
    assert downloader._rotation_counter == 16 * 250  # no lost increments
    assert len(firsts) == 4000
    assert all(len(downloader._rotated_accounts()) == 2 for _ in range(4))


def test_twenty_parallel_mixed_requests(client, upstream, fake_ydl, bench_tmp, two_accounts):
    upstream.web_api = lambda acc, url: FakeResp(200, {"items": [web_item(SC)]})
    upstream.threads = lambda acc, url: FakeResp(404, text="")
    jobs = [
        ("/media", {"shortcode": SC}, 200),
        ("/media", {"shortcode": "bad!code"}, 502),
        ("/story", {"media_id": "31415926535"}, 200),
        ("/story", {"media_id": "nope"}, 502),
        ("/threads", {"url": "https://www.threads.net/@a/post/Dabc"}, 502),
        ("/video", {"url": "stub://ok/?size=32768&delay=0.05"}, 200),
        ("/video", {"url": "stub://dlerror/?delay=0.05"}, 502),
        ("/video", {"url": "stub://boom/"}, 500),
        ("/video", {"url": "stub://enospc/"}, 500),
        ("/", {}, 200),
    ] * 2
    errors = []

    def run(job):
        path, params, expected = job
        try:
            r = client.get(path, params=params)
            if path == "/video" and expected == 200:
                assert len(r.content) == 32768
            return r.status_code
        except Exception as e:  # noqa: BLE001 - the point is to see any exception
            errors.append(repr(e))
            return None

    with ThreadPoolExecutor(20) as pool:
        statuses = list(pool.map(run, jobs))
    assert errors == []
    assert statuses == [j[2] for j in jobs]
    assert wait_until(lambda: not workdirs(bench_tmp))
