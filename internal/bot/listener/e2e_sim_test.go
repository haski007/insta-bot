package listener

import (
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestSim_HundredCycles runs 100 small download cycles against the stub world
// with failures and interruptions mixed in, then accounts for what is left
// behind: work files, bytes, goroutines, file descriptors, heap, and how many
// upstream requests one delivered reply costs.
//
//	go test -race -count=1 -run TestSim_HundredCycles -v ./internal/bot/listener/
//
// Set INSTABOT_SIM_REPORT=<file> to also write the report to a file.
func TestSim_HundredCycles(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	w := newStubWorld(t)
	w.client.InfoTimeout = 250 * time.Millisecond
	cdn := w.cdn.srv.URL

	const (
		cycles    = 100
		batchSize = 10
	)
	type outcome string
	const (
		okVideo     outcome = "ok_video"
		okCarousel  outcome = "ok_carousel"
		loader502   outcome = "instloader_502"
		cdn404      outcome = "cdn_404"
		loaderHang  outcome = "instloader_hang"
		cdnCutShort outcome = "cdn_cut_mid_body"
	)
	plan := func(i int) outcome {
		switch i % 20 {
		case 3:
			return loader502
		case 7:
			return cdn404
		case 11:
			return loaderHang
		case 15:
			return okCarousel
		case 19:
			return cdnCutShort
		default:
			return okVideo
		}
	}
	reel := func(code, videoURL string) string {
		return fmt.Sprintf(`{"shortcode":%[1]q,"is_video":true,"url":"%[2]s/i/%[1]s.jpg","video_url":%[3]q,"caption":"c","owner":"sim","likes":1,"comments":1,"media":[{"is_video":true,"url":"%[2]s/i/%[1]s.jpg","video_url":%[3]q}]}`, code, cdn, videoURL)
	}
	for i := 0; i < cycles; i++ {
		code := fmt.Sprintf("Sim%04d", i)
		switch plan(i) {
		case loader502:
			w.loader.on("media:"+code, loaderReply{Status: http.StatusBadGateway, Body: `{"detail":"stub"}`})
		case cdn404:
			w.loader.on("media:"+code, loaderReply{Body: reel(code, cdn+"/v/"+code+".mp4?status=404")})
		case loaderHang:
			w.loader.on("media:"+code, loaderReply{Hold: make(chan struct{})})
		case cdnCutShort:
			w.loader.on("media:"+code, loaderReply{Body: reel(code, cdn+"/v/"+code+".mp4?cut=1000")})
		case okCarousel:
			w.loader.on("media:"+code, loaderReply{Body: fmt.Sprintf(
				`{"shortcode":%[1]q,"media":[{"url":"%[2]s/i/%[1]sa.jpg"},{"is_video":true,"url":"%[2]s/i/%[1]sb.jpg","video_url":"%[2]s/v/%[1]sb.mp4"},{"url":"%[2]s/i/%[1]sc.jpg"}]}`, code, cdn)})
		}
	}

	// Warm-up cycle so connection pools and lazy initialisation are not
	// counted as growth.
	w.text(-299999, "warmup", "https://www.instagram.com/reel/SimWarmUp/")
	eventually(t, stubWait, "warm-up reply", func() bool { return len(w.tg.sentTo(-299999)) == 1 })
	before := takeSnapshot(w, tmp)

	chatOf := func(i int) int64 { return int64(-200000 - i) }
	started := make([]time.Time, cycles)
	for batch := 0; batch < cycles; batch += batchSize {
		for i := batch; i < batch+batchSize; i++ {
			started[i] = time.Now()
			w.text(chatOf(i), fmt.Sprintf("u%d", i), fmt.Sprintf("https://www.instagram.com/reel/Sim%04d/", i))
		}
		// Soft wait: a cycle that never answers is reported below, not fatal here.
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			answered := 0
			for i := batch; i < batch+batchSize; i++ {
				if len(w.tg.sentTo(chatOf(i))) > 0 {
					answered++
				}
			}
			if answered == batchSize {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	time.Sleep(300 * time.Millisecond) // let stray second replies show up, if any
	stuck := w.loader.inflightNow()
	after := takeSnapshot(w, tmp)

	// ---- verdict per cycle
	latency := map[outcome][]time.Duration{}
	delivered, userErrors, wrong, unanswered := 0, 0, 0, 0
	for i := 0; i < cycles; i++ {
		sent := w.tg.sentTo(chatOf(i))
		kind := plan(i)
		if len(sent) == 0 {
			unanswered++
			t.Errorf("cycle %d (%s): the user never got an answer", i, kind)
			continue
		}
		latency[kind] = append(latency[kind], sent[0].At.Sub(started[i]))
		want := "sendMessage"
		switch kind {
		case okVideo:
			want = "sendVideo"
		case okCarousel:
			want = "sendMediaGroup"
		}
		if len(sent) != 1 || sent[0].Method != want {
			wrong++
			t.Errorf("cycle %d (%s): telegram calls %v, want one %s", i, kind, methods(sent), want)
			continue
		}
		if want == "sendMessage" {
			userErrors++
		} else {
			delivered++
		}
	}

	// ---- accounting
	loaderHits := w.loader.totalHits() - 1 // minus warm-up
	retries := 0
	for i := 0; i < cycles; i++ {
		if h := w.loader.hitsFor(fmt.Sprintf("media:Sim%04d", i)); h != 1 {
			retries += h - 1
		}
	}
	var report strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&report, format+"\n", args...) }
	line("cycles: %d (batches of %d) | delivered: %d | answered with an error/fallback: %d | wrong outcome: %d | never answered: %d | still in flight at instloader: %d",
		cycles, batchSize, delivered, userErrors, wrong, unanswered, stuck)
	line("instloader requests: %d (%.2f per delivered reply, %d repeats) | peak in flight: %d | update queue tail: %d",
		loaderHits, float64(loaderHits)/float64(delivered), retries, w.loader.peakInflight(), len(w.updates))
	line("cdn requests: %d, bytes served: %d | telegram calls: %d", w.cdn.totalHits(), w.cdn.bytes.Load(), len(w.tg.sent()))
	line("work files in TMPDIR: %d -> %d (%d -> %d bytes) | ./resources entries: %d -> %d",
		before.tmpFiles, after.tmpFiles, before.tmpBytes, after.tmpBytes, before.resourcesFiles, after.resourcesFiles)
	line("goroutines: %d -> %d | open fds: %d -> %d (both net of %d -> %d pooled redis connections) | heap in use: %d KiB -> %d KiB",
		before.goroutines, after.goroutines, before.fds, after.fds, before.redisConns, after.redisConns, before.heapKiB, after.heapKiB)
	line("log output: %d bytes total, %d bytes per cycle", after.logBytes-before.logBytes, (after.logBytes-before.logBytes)/cycles)
	kinds := make([]string, 0, len(latency))
	for k := range latency {
		kinds = append(kinds, string(k))
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		d := latency[outcome(k)]
		sort.Slice(d, func(a, b int) bool { return d[a] < d[b] })
		line("time to answer %-18s n=%-3d p50=%-8s p95=%-8s max=%s", k, len(d),
			d[len(d)/2].Round(time.Millisecond), d[len(d)*95/100].Round(time.Millisecond), d[len(d)-1].Round(time.Millisecond))
	}
	t.Log("\n" + report.String())
	if path := os.Getenv("INSTABOT_SIM_REPORT"); path != "" {
		if err := os.WriteFile(path, []byte(report.String()), 0o644); err != nil {
			t.Errorf("write report: %v", err)
		}
	}

	// ---- regression guards
	if after.tmpFiles != before.tmpFiles || after.tmpBytes != before.tmpBytes {
		t.Errorf("work files left in TMPDIR: %d files, %d bytes", after.tmpFiles-before.tmpFiles, after.tmpBytes-before.tmpBytes)
	}
	if after.resourcesFiles != before.resourcesFiles {
		t.Errorf("./resources changed: %d -> %d entries", before.resourcesFiles, after.resourcesFiles)
	}
	if retries != 0 {
		t.Errorf("instloader was asked %d extra times", retries)
	}
	if stuck != 0 {
		t.Errorf("%d requests are still held open at instloader", stuck)
	}
	if after.goroutines > before.goroutines+2 {
		t.Errorf("goroutines grew from %d to %d", before.goroutines, after.goroutines)
	}
	if after.fds > before.fds+2 {
		t.Errorf("open file descriptors grew from %d to %d", before.fds, after.fds)
	}
	if after.heapKiB > before.heapKiB+32*1024 {
		t.Errorf("heap grew from %d KiB to %d KiB", before.heapKiB, after.heapKiB)
	}
	if len(w.updates) != 0 {
		t.Errorf("%d updates still queued", len(w.updates))
	}
}

type simSnapshot struct {
	// goroutines and fds exclude pooled Redis connections: miniredis runs in
	// this process, so each pooled connection costs two stub goroutines and
	// two descriptors here. The pool is bounded and reused, not a leak.
	goroutines     int
	fds            int
	redisConns     int
	heapKiB        uint64
	tmpFiles       int
	tmpBytes       int64
	resourcesFiles int
	logBytes       int
}

// takeSnapshot measures the idle state: keep-alive connections are closed
// first so they do not show up as descriptor or goroutine growth.
func takeSnapshot(w *stubWorld, tmp string) simSnapshot {
	w.base.CloseIdleConnections()
	var s simSnapshot
	prev, same := -1, 0
	for i := 0; i < 100 && same < 3; i++ { // settle: closed connections unwind asynchronously
		time.Sleep(20 * time.Millisecond)
		s.redisConns = int(w.rdb.PoolStats().TotalConns)
		s.goroutines = runtime.NumGoroutine() - 2*s.redisConns
		s.fds = countOpenFDs() - 2*s.redisConns
		if s.goroutines+s.fds == prev {
			same++
		} else {
			same = 0
		}
		prev = s.goroutines + s.fds
	}
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	s.heapKiB = m.HeapAlloc / 1024
	_ = filepath.WalkDir(tmp, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		s.tmpFiles++
		if info, err := d.Info(); err == nil {
			s.tmpBytes += info.Size()
		}
		return nil
	})
	if entries, err := os.ReadDir(tmpDirPath); err == nil {
		s.resourcesFiles = len(entries)
	}
	s.logBytes = w.logs.Len()
	return s
}

func countOpenFDs() int {
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		return 0
	}
	return len(entries)
}
