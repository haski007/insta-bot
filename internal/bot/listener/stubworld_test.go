package listener

// Local stub world for end-to-end tests of the media path:
//
//	Telegram update -> InstaBotService -> Redis (miniredis) -> instloader stub
//	-> CDN stub -> Telegram Bot API stub.
//
// Nothing here talks to the real network: http.DefaultTransport is replaced by
// a guard that only lets loopback requests through and answers instagram.com
// share links from an in-test table. Any other outbound request fails the test.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/sirupsen/logrus"

	"github.com/haski007/insta-bot/internal/clients/instloader"
	"github.com/haski007/insta-bot/internal/clients/tiktokapi"
	"github.com/haski007/insta-bot/internal/clients/twitter"
	redisWrapper "github.com/haski007/insta-bot/internal/storage/redis"
)

const (
	stubCreatorID    = int64(999000)
	stubDefaultBytes = int64(64 * 1024)
	// stubWait is how long a test waits for something the stubs should see.
	stubWait = 5 * time.Second
)

var zeroChunk = make([]byte, 64*1024)

// writePayload writes a deterministic body: a header naming the payload, then
// zeros up to size. It returns how many bytes the writer accepted.
func writePayload(w io.Writer, name string, size int64) (int64, error) {
	head := []byte("PAYLOAD:" + name + "\n")
	if int64(len(head)) > size {
		head = head[:size]
	}
	var written int64
	n, err := w.Write(head)
	written += int64(n)
	if err != nil {
		return written, err
	}
	for written < size {
		chunk := zeroChunk
		if rem := size - written; rem < int64(len(chunk)) {
			chunk = chunk[:rem]
		}
		n, err := w.Write(chunk)
		written += int64(n)
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

func payloadSHA(name string, size int64) string {
	h := sha256.New()
	_, _ = writePayload(h, name, size)
	return hex.EncodeToString(h.Sum(nil))
}

// ---------------------------------------------------------------- Telegram

type tgFile struct {
	Field string
	Size  int64
	SHA   string
}

type tgCall struct {
	Method  string
	ChatID  int64
	ReplyTo int
	Text    string
	Caption string
	Files   []tgFile
	At      time.Time
}

type tgFailure struct {
	Code        int
	Description string
}

type fakeTelegram struct {
	srv    *httptest.Server
	mu     sync.Mutex
	calls  []tgCall
	fail   map[string]tgFailure
	nextID int
}

func newFakeTelegram() *fakeTelegram {
	f := &fakeTelegram{fail: map[string]tgFailure{}, nextID: 1000}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

func (f *fakeTelegram) endpoint() string { return f.srv.URL + "/bot%s/%s" }

func (f *fakeTelegram) failMethod(method string, code int, description string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[method] = tgFailure{Code: code, Description: description}
}

func (f *fakeTelegram) handle(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	call := tgCall{Method: parts[len(parts)-1], At: time.Now()}
	fields := map[string]string{}

	ct, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct == "multipart/form-data" {
		// Stream the parts: ParseMultipartForm would spill big uploads into
		// temp files and distort the work-file accounting of the simulation.
		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if p.FileName() != "" {
				h := sha256.New()
				n, _ := io.Copy(h, p)
				call.Files = append(call.Files, tgFile{Field: p.FormName(), Size: n, SHA: hex.EncodeToString(h.Sum(nil))})
				continue
			}
			b, _ := io.ReadAll(io.LimitReader(p, 1<<20))
			fields[p.FormName()] = string(b)
		}
	} else {
		_ = r.ParseForm()
		for k := range r.PostForm {
			fields[k] = r.PostForm.Get(k)
		}
	}
	call.ChatID, _ = strconv.ParseInt(fields["chat_id"], 10, 64)
	call.ReplyTo, _ = strconv.Atoi(fields["reply_to_message_id"])
	call.Text = fields["text"]
	call.Caption = fields["caption"]

	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.nextID++
	id := f.nextID
	failure, failing := f.fail[call.Method]
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	if failing {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": failure.Code, "description": failure.Description})
		return
	}

	message := fmt.Sprintf(`{"message_id":%d,"date":1,"chat":{"id":%d,"type":"supergroup"}}`, id, call.ChatID)
	var result string
	switch call.Method {
	case "getMe":
		result = `{"id":4242,"is_bot":true,"first_name":"stub","username":"stub_bot"}`
	case "getUpdates":
		result = `[]`
	case "sendMediaGroup":
		n := len(call.Files)
		if n == 0 {
			n = 1
		}
		result = "[" + strings.TrimSuffix(strings.Repeat(message+",", n), ",") + "]"
	case "setMyCommands", "setMessageReaction", "deleteMessage":
		result = `true`
	default:
		result = message
	}
	_, _ = io.WriteString(w, `{"ok":true,"result":`+result+`}`)
}

// sent returns every recorded call except the getMe handshake.
func (f *fakeTelegram) sent() []tgCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]tgCall, 0, len(f.calls))
	for _, c := range f.calls {
		if c.Method != "getMe" {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeTelegram) sentTo(chatID int64) []tgCall {
	var out []tgCall
	for _, c := range f.sent() {
		if c.ChatID == chatID {
			out = append(out, c)
		}
	}
	return out
}

// -------------------------------------------------------------- instloader

type loaderReply struct {
	Status int
	Body   string
	Delay  time.Duration
	// Hold keeps the request open until Hold is closed, the client goes away
	// or the world shuts down. A nil channel means "answer right away".
	Hold chan struct{}

	// /video only: body size and metadata headers.
	VideoBytes int64
	VideoTitle string
	VideoDesc  string
}

type fakeInstloader struct {
	srv         *httptest.Server
	cdnURL      string
	done        chan struct{}
	mu          sync.Mutex
	rules       map[string]loaderReply
	hits        map[string]int
	inflight    int
	maxInflight int
	videoBytes  atomic.Int64
}

func newFakeInstloader(cdnURL string, done chan struct{}) *fakeInstloader {
	f := &fakeInstloader{cdnURL: cdnURL, done: done, rules: map[string]loaderReply{}, hits: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

func (f *fakeInstloader) on(key string, reply loaderReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules[key] = reply
}

func (f *fakeInstloader) hitsFor(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[key]
}

func (f *fakeInstloader) totalHits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, v := range f.hits {
		n += v
	}
	return n
}

func (f *fakeInstloader) inflightNow() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inflight
}

func (f *fakeInstloader) peakInflight() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maxInflight
}

// singleVideoJSON is what instloader returns for a one-video reel.
func (f *fakeInstloader) singleVideoJSON(shortcode string) string {
	video := fmt.Sprintf("%s/v/%s.mp4", f.cdnURL, shortcode)
	image := fmt.Sprintf("%s/i/%s.jpg", f.cdnURL, shortcode)
	return fmt.Sprintf(`{"shortcode":%q,"is_video":true,"url":%q,"video_url":%q,"caption":"caption of %s","owner":"owner_%s","likes":7,"comments":3,"timestamp":"","media":[{"is_video":true,"url":%q,"video_url":%q}]}`,
		shortcode, image, video, shortcode, shortcode, image, video)
}

func (f *fakeInstloader) handle(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var key string
	switch r.URL.Path {
	case "/media":
		key = "media:" + q.Get("shortcode")
	case "/story":
		key = "story:" + q.Get("media_id")
	case "/threads":
		key = "threads:" + q.Get("url")
	case "/video":
		key = "video:" + q.Get("url")
	default:
		http.NotFound(w, r)
		return
	}

	f.mu.Lock()
	f.hits[key]++
	f.inflight++
	if f.inflight > f.maxInflight {
		f.maxInflight = f.inflight
	}
	reply, ok := f.rules[key]
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inflight--
		f.mu.Unlock()
	}()

	if reply.Hold != nil {
		select {
		case <-reply.Hold:
		case <-r.Context().Done():
			return
		case <-f.done:
			return
		}
	}
	if reply.Delay > 0 {
		select {
		case <-time.After(reply.Delay):
		case <-r.Context().Done():
			return
		case <-f.done:
			return
		}
	}

	status := reply.Status
	if status == 0 {
		status = http.StatusOK
	}

	if r.URL.Path == "/video" && status == http.StatusOK {
		size := reply.VideoBytes
		if size == 0 {
			size = stubDefaultBytes
		}
		// FileResponse sends Content-Length and the URL-quoted metadata headers.
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.Header().Set("X-Video-Title", url.QueryEscape(reply.VideoTitle))
		w.Header().Set("X-Video-Description", url.QueryEscape(reply.VideoDesc))
		n, _ := writePayload(w, key, size)
		f.videoBytes.Add(n)
		return
	}

	body := reply.Body
	if !ok && r.URL.Path == "/media" {
		body = f.singleVideoJSON(q.Get("shortcode"))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// --------------------------------------------------------------------- CDN

// fakeCDN serves /v/<name>.mp4 and /i/<name>.jpg. Query parameters:
// size=<bytes>, status=<http status>, nolen=1 (chunked, no Content-Length),
// cut=<bytes> (drop the connection after that many body bytes).
type fakeCDN struct {
	srv   *httptest.Server
	mu    sync.Mutex
	hits  map[string]int
	bytes atomic.Int64
}

func newFakeCDN() *fakeCDN {
	f := &fakeCDN{hits: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

func cdnName(path string) string {
	name := path[strings.LastIndex(path, "/")+1:]
	if i := strings.LastIndex(name, "."); i > 0 {
		name = name[:i]
	}
	return name
}

func (f *fakeCDN) handle(w http.ResponseWriter, r *http.Request) {
	name := cdnName(r.URL.Path)
	f.mu.Lock()
	f.hits[name]++
	f.mu.Unlock()

	q := r.URL.Query()
	if s := q.Get("status"); s != "" {
		code, _ := strconv.Atoi(s)
		http.Error(w, "stub status", code)
		return
	}
	size := stubDefaultBytes
	if s := q.Get("size"); s != "" {
		size, _ = strconv.ParseInt(s, 10, 64)
	}
	if q.Get("nolen") == "" {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	if q.Get("nolen") != "" {
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}
	if s := q.Get("cut"); s != "" {
		cut, _ := strconv.ParseInt(s, 10, 64)
		n, _ := writePayload(w, name, cut)
		f.bytes.Add(n)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		panic(http.ErrAbortHandler)
	}
	n, _ := writePayload(w, name, size)
	f.bytes.Add(n)
}

func (f *fakeCDN) hitsFor(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[name]
}

func (f *fakeCDN) totalHits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, v := range f.hits {
		n += v
	}
	return n
}

// ----------------------------------------------------------- network guard

// guardTransport stands in for http.DefaultTransport during a test.
type guardTransport struct {
	base    http.RoundTripper
	mu      sync.Mutex
	share   map[string]string // instagram.com URL -> Location header
	igHits  int
	blocked []string
}

func (g *guardTransport) redirect(from, to string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.share[from] = to
}

func (g *guardTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	host := r.URL.Hostname()
	if isInstagramHost(host) {
		g.mu.Lock()
		g.igHits++
		to, ok := g.share[r.URL.String()]
		g.mu.Unlock()
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: r}
		if ok {
			resp.StatusCode = http.StatusFound
			resp.Header.Set("Location", to)
		}
		return resp, nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return g.base.RoundTrip(r)
	}
	g.mu.Lock()
	g.blocked = append(g.blocked, r.URL.String())
	g.mu.Unlock()
	return nil, fmt.Errorf("stub world: outbound request to %q is blocked", host)
}

func (g *guardTransport) blockedRequests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.blocked...)
}

// -------------------------------------------------------------------- world

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type stubWorld struct {
	t        *testing.T
	tg       *fakeTelegram
	loader   *fakeInstloader
	cdn      *fakeCDN
	guard    *guardTransport
	base     *http.Transport
	mr       *miniredis.Miniredis
	rdb      *redis.Client
	client   *instloader.Client
	svc      *InstaBotService
	updates  chan tgbotapi.Update
	poolDone chan struct{}
	done     chan struct{}
	logs     *lockedBuffer

	closeUpdates sync.Once
	closeRedis   sync.Once
	nextUpdate   atomic.Int64
	nextMessage  atomic.Int64
	baseline     int
}

func newStubWorld(t *testing.T) *stubWorld {
	t.Helper()
	w := &stubWorld{
		t:        t,
		updates:  make(chan tgbotapi.Update, 256),
		poolDone: make(chan struct{}),
		done:     make(chan struct{}),
		logs:     &lockedBuffer{},
		baseline: runtime.NumGoroutine(),
	}
	w.nextUpdate.Store(5000)
	w.nextMessage.Store(100)

	base := &http.Transport{}
	w.base = base
	w.guard = &guardTransport{base: base, share: map[string]string{}}
	origTransport := http.DefaultTransport
	http.DefaultTransport = w.guard

	w.tg = newFakeTelegram()
	w.cdn = newFakeCDN()
	w.loader = newFakeInstloader(w.cdn.srv.URL, w.done)

	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("start miniredis: %v", err)
	}
	w.mr = mr
	// IdleCheckFrequency -1: go-redis v6 would otherwise leave a pool reaper
	// goroutine behind for up to a minute after Close.
	w.rdb = redis.NewClient(&redis.Options{Addr: mr.Addr(), IdleCheckFrequency: -1})
	store, err := redisWrapper.NewClient(w.rdb, time.Minute, time.Hour)
	if err != nil {
		t.Fatalf("redis wrapper: %v", err)
	}

	bot, err := tgbotapi.NewBotAPIWithClient("TESTTOKEN", w.tg.endpoint(), &http.Client{})
	if err != nil {
		t.Fatalf("stub bot api: %v", err)
	}

	loaderURL, _ := url.Parse(w.loader.srv.URL)
	w.client = instloader.NewClient(loaderURL)

	logger := logrus.New()
	logger.SetOutput(w.logs)
	logger.SetLevel(logrus.DebugLevel)
	origLogOut := logrus.StandardLogger().Out
	logrus.SetOutput(w.logs)

	w.svc = NewInstaBotService(
		context.Background(), bot, w.client, stubCreatorID, w.updates, 800,
		tiktokapi.New(), twitter.New(), 720, store,
		nil, nil, nil, nil, nil, 1000, "escalate",
	).SetLogger(logger)

	go func() {
		defer close(w.poolDone)
		_ = w.svc.StartPool()
	}()

	t.Cleanup(func() {
		w.stopPool()
		// Releases stub handlers that are still holding a request, so the
		// servers below can close; handlers still in flight then fail fast.
		close(w.done)

		w.tg.srv.Close()
		w.loader.srv.Close()
		w.cdn.srv.Close()
		base.CloseIdleConnections()
		_ = w.rdb.Close()
		w.stopRedis()
		http.DefaultTransport = origTransport
		logrus.SetOutput(origLogOut)

		if blocked := w.guard.blockedRequests(); len(blocked) > 0 {
			t.Errorf("handlers tried to reach the real network: %v", blocked)
		}
		w.assertNoGoroutineLeak()
	})
	return w
}

// stopPool closes the update channel (what StopReceivingUpdates leads to) and
// waits for StartPool to return.
func (w *stubWorld) stopPool() {
	w.closeUpdates.Do(func() { close(w.updates) })
	select {
	case <-w.poolDone:
	case <-time.After(5 * time.Second):
		w.t.Errorf("StartPool did not return after the update channel was closed")
	}
}

// stopRedis shuts miniredis down; tests call it early to simulate an outage.
func (w *stubWorld) stopRedis() {
	w.closeRedis.Do(w.mr.Close)
}

func (w *stubWorld) assertNoGoroutineLeak() {
	w.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if runtime.NumGoroutine() <= w.baseline {
			return
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	var stacks bytes.Buffer
	_ = pprof.Lookup("goroutine").WriteTo(&stacks, 1)
	w.t.Errorf("goroutine leak: %d running, %d before the test\n%s", runtime.NumGoroutine(), w.baseline, stacks.String())
}

// text enqueues a plain text message and returns its message id.
func (w *stubWorld) text(chatID int64, user, text string) int {
	msgID := int(w.nextMessage.Add(1))
	w.push(w.update(chatID, msgID, user, text))
	return msgID
}

func (w *stubWorld) update(chatID int64, msgID int, user, text string) tgbotapi.Update {
	msg := &tgbotapi.Message{
		MessageID: msgID,
		Text:      text,
		Chat:      &tgbotapi.Chat{ID: chatID, Type: "supergroup", Title: fmt.Sprintf("chat %d", chatID)},
		From:      &tgbotapi.User{ID: chatID*10 + 1, UserName: user},
	}
	if strings.HasPrefix(text, "/") {
		cmd := strings.Fields(text)[0]
		msg.Entities = []tgbotapi.MessageEntity{{Type: "bot_command", Offset: 0, Length: len(cmd)}}
	}
	return tgbotapi.Update{UpdateID: int(w.nextUpdate.Add(1)), Message: msg}
}

func (w *stubWorld) push(u tgbotapi.Update) {
	select {
	case w.updates <- u:
	case <-time.After(5 * time.Second):
		w.t.Fatalf("update channel is full")
	}
}

func eventually(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for: %s", timeout, what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// never asserts that cond stays false for the whole window.
func never(t *testing.T, window time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(window)
	for time.Now().Before(deadline) {
		if cond() {
			t.Fatalf("unexpected: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func methods(calls []tgCall) []string {
	out := make([]string, 0, len(calls))
	for _, c := range calls {
		out = append(out, c.Method)
	}
	return out
}
