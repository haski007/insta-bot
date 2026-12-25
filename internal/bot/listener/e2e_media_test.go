package listener

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func callsByMethod(calls []tgCall, method string) []tgCall {
	var out []tgCall
	for _, c := range calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func TestE2E_ReelLink_RepliesWithVideo(t *testing.T) {
	w := newStubWorld(t)
	const chat = int64(-100111)
	const shortcode = "AbC123_x-9"

	msgID := w.text(chat, "alice", "дивись https://www.instagram.com/reel/"+shortcode+"/?igsh=zzz")

	eventually(t, stubWait, "video reply", func() bool {
		return len(callsByMethod(w.tg.sentTo(chat), "sendVideo")) == 1
	})
	video := callsByMethod(w.tg.sentTo(chat), "sendVideo")[0]
	if video.ReplyTo != msgID {
		t.Errorf("reply_to_message_id=%d want %d", video.ReplyTo, msgID)
	}
	if len(video.Files) != 1 || video.Files[0].SHA != payloadSHA(shortcode, stubDefaultBytes) {
		t.Errorf("uploaded file does not match the CDN payload: %+v", video.Files)
	}
	if got := w.loader.hitsFor("media:" + shortcode); got != 1 {
		t.Errorf("instloader /media hits=%d want 1", got)
	}
	if got := w.cdn.hitsFor(shortcode); got != 1 {
		t.Errorf("cdn hits=%d want 1", got)
	}

	// Redis leg of the path: the message lands in the chat history.
	historyKey := fmt.Sprintf("message/%d/%d", chat, msgID)
	eventually(t, stubWait, "message saved to redis history", func() bool { return w.mr.Exists(historyKey) })
}

func TestE2E_ShareLink_ResolvesAndRepliesWithVideo(t *testing.T) {
	w := newStubWorld(t)
	const chat = int64(-100112)
	const share = "https://www.instagram.com/share/reel/BAbc123"
	w.guard.redirect(share, "https://www.instagram.com/reel/ShAre_77/?utm=x")

	msgID := w.text(chat, "bob", share)

	eventually(t, stubWait, "video reply", func() bool {
		return len(callsByMethod(w.tg.sentTo(chat), "sendVideo")) == 1
	})
	video := callsByMethod(w.tg.sentTo(chat), "sendVideo")[0]
	if video.ReplyTo != msgID || len(video.Files) != 1 || video.Files[0].SHA != payloadSHA("ShAre_77", stubDefaultBytes) {
		t.Errorf("unexpected reply: %+v", video)
	}
	if got := w.loader.hitsFor("media:ShAre_77"); got != 1 {
		t.Errorf("instloader hits for resolved shortcode=%d want 1", got)
	}
}

func TestE2E_ShareLink_LoginWall_SendsError(t *testing.T) {
	w := newStubWorld(t)
	const chat = int64(-100113)
	const share = "https://www.instagram.com/share/XyZ987"
	w.guard.redirect(share, "https://www.instagram.com/accounts/login/?next=/reel/abc/")

	w.text(chat, "bob", share)

	eventually(t, stubWait, "error message", func() bool { return len(w.tg.sentTo(chat)) == 1 })
	got := w.tg.sentTo(chat)[0]
	if got.Method != "sendMessage" || !strings.Contains(got.Text, "Could not open this Instagram share link") {
		t.Errorf("unexpected reply: %+v", got)
	}
	if hits := w.loader.totalHits(); hits != 0 {
		t.Errorf("instloader was called %d times for an unresolved share link", hits)
	}
}

func TestE2E_Carousel_SendsMediaGroup(t *testing.T) {
	w := newStubWorld(t)
	const chat = int64(-100114)
	cdn := w.cdn.srv.URL
	w.loader.on("media:Car0usel", loaderReply{Body: fmt.Sprintf(
		`{"shortcode":"Car0usel","is_video":false,"url":"%[1]s/i/slide1.jpg","video_url":null,"caption":"c","owner":"o","likes":1,"comments":1,"media":[`+
			`{"is_video":false,"url":"%[1]s/i/slide1.jpg","video_url":null},`+
			`{"is_video":true,"url":"%[1]s/i/slide2.jpg","video_url":"%[1]s/v/slide2.mp4"},`+
			`{"is_video":false,"url":"%[1]s/i/slide3.jpg","video_url":null}]}`, cdn)})

	msgID := w.text(chat, "carol", "https://www.instagram.com/p/Car0usel/")

	eventually(t, stubWait, "media group", func() bool {
		return len(callsByMethod(w.tg.sentTo(chat), "sendMediaGroup")) == 1
	})
	group := callsByMethod(w.tg.sentTo(chat), "sendMediaGroup")[0]
	if group.ReplyTo != msgID || len(group.Files) != 3 {
		t.Fatalf("unexpected media group: reply_to=%d files=%d", group.ReplyTo, len(group.Files))
	}
	for i, name := range []string{"slide1", "slide2", "slide3"} {
		if group.Files[i].SHA != payloadSHA(name, stubDefaultBytes) {
			t.Errorf("slide %d does not match payload %s", i, name)
		}
	}
}

// Malformed links must never reach instloader (and Instagram behind it) with a
// garbage shortcode: every such call spends the account's request budget.
func TestE2E_BadLinkFormat(t *testing.T) {
	cases := []struct {
		name      string
		text      string
		wantCode  string // shortcode instloader must be asked for; "" = none
		wantError bool   // user gets an error message instead of a video
	}{
		{"trailing dot after slash", "глянь https://www.instagram.com/reel/AbC123/.", "AbC123", false},
		{"trailing dot", "https://www.instagram.com/reel/AbC123.", "AbC123", false},
		{"trailing comma", "https://www.instagram.com/p/AbC123, норм", "AbC123", false},
		{"in parentheses", "(https://www.instagram.com/p/AbC123/)", "AbC123", false},
		{"comment permalink", "https://www.instagram.com/p/AbC123/c/17900112233/", "AbC123", false},
		{"username prefix", "https://www.instagram.com/someuser/reel/AbC123/", "AbC123", false},
		{"no shortcode", "https://www.instagram.com/p/", "", true},
		{"illegal characters", "https://www.instagram.com/reel/abc!def/", "", true},
		{"encoded space", "https://www.instagram.com/p/%20/", "", true},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newStubWorld(t)
			chat := int64(-100200 - i)

			w.text(chat, "dave", tc.text)

			if tc.wantError {
				eventually(t, stubWait, "error message", func() bool { return len(w.tg.sentTo(chat)) >= 1 })
				time.Sleep(50 * time.Millisecond)
				sent := w.tg.sentTo(chat)
				if len(sent) != 1 || sent[0].Method != "sendMessage" || !strings.Contains(sent[0].Text, ErrInternalServerError) {
					t.Errorf("want exactly one error message, got %v", methods(sent))
				}
				if hits := w.loader.totalHits(); hits != 0 {
					t.Errorf("instloader was called %d times for a malformed link", hits)
				}
				return
			}

			eventually(t, stubWait, "video reply", func() bool {
				return len(callsByMethod(w.tg.sentTo(chat), "sendVideo")) == 1
			})
			if got := w.loader.hitsFor("media:" + tc.wantCode); got != 1 {
				t.Errorf("instloader hits for %q=%d want 1", tc.wantCode, got)
			}
			if total := w.loader.totalHits(); total != 1 {
				t.Errorf("instloader total hits=%d want 1", total)
			}
		})
	}
}

func TestE2E_SourceUnavailable(t *testing.T) {
	t.Run("instloader 502", func(t *testing.T) {
		w := newStubWorld(t)
		const chat = int64(-100301)
		w.loader.on("media:Gone502", loaderReply{Status: http.StatusBadGateway, Body: `{"detail":"web api http 404"}`})

		w.text(chat, "erin", "https://www.instagram.com/reel/Gone502/")

		eventually(t, stubWait, "error message", func() bool { return len(w.tg.sentTo(chat)) == 1 })
		got := w.tg.sentTo(chat)[0]
		if got.Method != "sendMessage" || !strings.Contains(got.Text, ErrInternalServerError) {
			t.Errorf("unexpected reply: %+v", got)
		}
		if w.cdn.totalHits() != 0 {
			t.Errorf("cdn must not be touched when instloader fails")
		}
	})

	t.Run("instloader down", func(t *testing.T) {
		w := newStubWorld(t)
		const chat = int64(-100302)
		w.loader.srv.Close()

		w.text(chat, "erin", "https://www.instagram.com/reel/Refused1/")

		eventually(t, stubWait, "error message", func() bool { return len(w.tg.sentTo(chat)) == 1 })
		if got := w.tg.sentTo(chat)[0]; !strings.Contains(got.Text, ErrInternalServerError) {
			t.Errorf("unexpected reply: %+v", got)
		}
	})

	t.Run("instloader answers garbage", func(t *testing.T) {
		w := newStubWorld(t)
		const chat = int64(-100303)
		w.loader.on("media:Garbage1", loaderReply{Body: `<html>not json</html>`})

		w.text(chat, "erin", "https://www.instagram.com/reel/Garbage1/")

		eventually(t, stubWait, "error message", func() bool { return len(w.tg.sentTo(chat)) == 1 })
		if got := w.tg.sentTo(chat)[0]; !strings.Contains(got.Text, ErrInternalServerError) {
			t.Errorf("unexpected reply: %+v", got)
		}
	})

	// What instloader before the fix answered when its last attempt failed
	// with an empty error text: status 200 and no media.
	t.Run("instloader answers 200 without media", func(t *testing.T) {
		w := newStubWorld(t)
		const chat = int64(-100305)
		w.loader.on("media:NoMedia1", loaderReply{Body: `{"error":"","_attempts":["PostChangedException"]}`})

		w.text(chat, "erin", "https://www.instagram.com/reel/NoMedia1/")

		eventually(t, stubWait, "error message", func() bool { return len(w.tg.sentTo(chat)) == 1 })
		if got := w.tg.sentTo(chat)[0]; got.Method != "sendMessage" || !strings.Contains(got.Text, ErrInternalServerError) {
			t.Errorf("unexpected reply: %+v", got)
		}
		if w.cdn.totalHits() != 0 {
			t.Errorf("cdn must not be touched when there is nothing to download")
		}
	})

	t.Run("cdn 404 falls back to post text", func(t *testing.T) {
		w := newStubWorld(t)
		const chat = int64(-100304)
		cdn := w.cdn.srv.URL
		w.loader.on("media:CdnGone1", loaderReply{Body: fmt.Sprintf(
			`{"shortcode":"CdnGone1","is_video":true,"url":"%[1]s/i/x.jpg","video_url":"%[1]s/v/x.mp4?status=404","caption":"hello","owner":"someone","likes":5,"comments":2,"media":[{"is_video":true,"url":"%[1]s/i/x.jpg","video_url":"%[1]s/v/x.mp4?status=404"}]}`, cdn)})

		w.text(chat, "erin", "https://www.instagram.com/reel/CdnGone1/")

		eventually(t, stubWait, "fallback message", func() bool { return len(w.tg.sentTo(chat)) == 1 })
		got := w.tg.sentTo(chat)[0]
		if got.Method != "sendMessage" || !strings.Contains(got.Text, "@someone") {
			t.Errorf("unexpected fallback: %+v", got)
		}
	})
}

// Three requests for the same link at the same moment: each chat gets its own
// reply to its own message. There is no de-duplication, so instloader is asked
// three times.
func TestE2E_IdenticalConcurrentRequests(t *testing.T) {
	w := newStubWorld(t)
	const chatA, chatB = int64(-100401), int64(-100402)
	const shortcode = "SameReel1"
	hold := make(chan struct{})
	w.loader.on("media:"+shortcode, loaderReply{Hold: hold, Body: w.loader.singleVideoJSON(shortcode)})
	link := "https://www.instagram.com/reel/" + shortcode + "/"

	want := map[string]bool{}
	want[fmt.Sprintf("%d/%d", chatA, w.text(chatA, "alice", link))] = true
	want[fmt.Sprintf("%d/%d", chatB, w.text(chatB, "bob", link))] = true
	want[fmt.Sprintf("%d/%d", chatA, w.text(chatA, "carol", link))] = true

	eventually(t, stubWait, "three requests in flight at once", func() bool { return w.loader.inflightNow() == 3 })
	close(hold)

	videos := func() []tgCall { return callsByMethod(w.tg.sent(), "sendVideo") }
	eventually(t, stubWait, "three video replies", func() bool { return len(videos()) == 3 })
	for _, v := range videos() {
		key := fmt.Sprintf("%d/%d", v.ChatID, v.ReplyTo)
		if !want[key] {
			t.Errorf("reply to an unexpected chat/message: %s", key)
		}
		delete(want, key)
		if len(v.Files) != 1 || v.Files[0].SHA != payloadSHA(shortcode, stubDefaultBytes) {
			t.Errorf("wrong payload in reply %s", key)
		}
	}
	if len(want) != 0 {
		t.Errorf("requests left without a reply: %v", want)
	}
	if got := w.loader.hitsFor("media:" + shortcode); got != 3 {
		t.Errorf("instloader hits=%d want 3 (no de-duplication)", got)
	}
}

// Known behaviour, kept visible on purpose: the bot does not remember update
// ids, so an update Telegram delivers twice (process restart before the next
// getUpdates call) is answered twice.
func TestE2E_RedeliveredUpdate_IsAnsweredTwice(t *testing.T) {
	w := newStubWorld(t)
	const chat = int64(-100501)
	u := w.update(chat, 777, "alice", "https://www.instagram.com/reel/Redeliver1/")

	w.push(u)
	w.push(u)

	videos := func() []tgCall { return callsByMethod(w.tg.sentTo(chat), "sendVideo") }
	eventually(t, stubWait, "two replies", func() bool { return len(videos()) == 2 })
	time.Sleep(100 * time.Millisecond)
	if got := len(videos()); got != 2 {
		t.Errorf("replies=%d want 2", got)
	}
	if got := w.loader.hitsFor("media:Redeliver1"); got != 2 {
		t.Errorf("instloader hits=%d want 2", got)
	}
}

func TestE2E_UserIsolation(t *testing.T) {
	t.Run("loader switch is per chat", func(t *testing.T) {
		w := newStubWorld(t)
		const chatA, chatB = int64(-100601), int64(-100602)

		w.text(chatA, "alice", "/disable_loader")
		eventually(t, stubWait, "loader disabled confirmation", func() bool {
			sent := w.tg.sentTo(chatA)
			return len(sent) == 1 && strings.Contains(sent[0].Text, "Loader disabled")
		})

		w.text(chatA, "alice", "https://www.instagram.com/reel/IsoChatA/")
		w.text(chatB, "bob", "https://www.instagram.com/reel/IsoChatB/")

		eventually(t, stubWait, "video for chat B", func() bool {
			return len(callsByMethod(w.tg.sentTo(chatB), "sendVideo")) == 1
		})
		never(t, 200*time.Millisecond, "chat A served while its loader is disabled", func() bool {
			return w.loader.hitsFor("media:IsoChatA") > 0 || len(w.tg.sentTo(chatA)) > 1
		})
		if !w.mr.Exists(fmt.Sprintf("%d/loader_disabled", chatA)) || w.mr.Exists(fmt.Sprintf("%d/loader_disabled", chatB)) {
			t.Errorf("loader_disabled flag is not scoped to chat A")
		}

		w.text(chatA, "alice", "/enable_loader")
		eventually(t, stubWait, "loader enabled confirmation", func() bool { return len(w.tg.sentTo(chatA)) == 2 })
		w.text(chatA, "alice", "https://www.instagram.com/reel/IsoChatA/")
		eventually(t, stubWait, "video for chat A after enabling", func() bool {
			return len(callsByMethod(w.tg.sentTo(chatA), "sendVideo")) == 1
		})
	})

	t.Run("no cross-talk under concurrency", func(t *testing.T) {
		w := newStubWorld(t)
		const chats = 20
		type request struct {
			msgID     int
			shortcode string
		}
		requests := map[int64]request{}
		for i := 0; i < chats; i++ {
			chat := int64(-100700 - i)
			shortcode := fmt.Sprintf("Cross%02d", i)
			requests[chat] = request{
				msgID:     w.text(chat, fmt.Sprintf("user%d", i), "https://www.instagram.com/reel/"+shortcode+"/"),
				shortcode: shortcode,
			}
		}

		eventually(t, 2*stubWait, "all chats answered", func() bool {
			return len(callsByMethod(w.tg.sent(), "sendVideo")) == chats
		})
		for chat, req := range requests {
			videos := callsByMethod(w.tg.sentTo(chat), "sendVideo")
			if len(videos) != 1 {
				t.Errorf("chat %d got %d videos", chat, len(videos))
				continue
			}
			if videos[0].ReplyTo != req.msgID || videos[0].Files[0].SHA != payloadSHA(req.shortcode, stubDefaultBytes) {
				t.Errorf("chat %d received someone else's reply", chat)
			}
		}
	})
}

// Known behaviour: with Redis unreachable the loader check fails closed (links
// are ignored) and the creator is notified for every incoming message.
func TestE2E_RedisDown_FailsClosed(t *testing.T) {
	w := newStubWorld(t)
	const chat = int64(-100801)
	w.stopRedis()

	for i := 0; i < 3; i++ {
		w.text(chat, "alice", fmt.Sprintf("https://www.instagram.com/reel/NoRedis%d/", i))
	}

	eventually(t, stubWait, "creator notified", func() bool { return len(w.tg.sentTo(stubCreatorID)) >= 1 })
	time.Sleep(200 * time.Millisecond)
	if hits := w.loader.totalHits(); hits != 0 {
		t.Errorf("instloader hits=%d want 0 while redis is down", hits)
	}
	if got := len(w.tg.sentTo(chat)); got != 0 {
		t.Errorf("chat got %d messages, want silence", got)
	}
	t.Logf("creator notifications for 3 messages while redis is down: %d", len(w.tg.sentTo(stubCreatorID)))
}

// A hung instloader must not hold the handler forever: the client gives up
// after InfoTimeout, the user is told, and the request is released.
func TestE2E_InstloaderHangs_TimesOutWithError(t *testing.T) {
	w := newStubWorld(t)
	const chat = int64(-100901)
	w.client.InfoTimeout = 300 * time.Millisecond
	w.loader.on("media:Hang0001", loaderReply{Hold: make(chan struct{})})

	start := time.Now()
	w.text(chat, "alice", "https://www.instagram.com/reel/Hang0001/")

	eventually(t, stubWait, "error message after the timeout", func() bool { return len(w.tg.sentTo(chat)) == 1 })
	if got := w.tg.sentTo(chat)[0]; got.Method != "sendMessage" || !strings.Contains(got.Text, ErrInternalServerError) {
		t.Errorf("unexpected reply: %+v", got)
	}
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond || elapsed > 3*time.Second {
		t.Errorf("error arrived after %s, want about 300ms", elapsed)
	}
	eventually(t, stubWait, "hung request released", func() bool { return w.loader.inflightNow() == 0 })
}

// Shutdown (the update channel closes) does not wait for handlers and does not
// cancel them; a handler stuck on instloader ends on its own timeout.
func TestE2E_ShutdownWhileRequestInFlight(t *testing.T) {
	w := newStubWorld(t)
	const chat = int64(-100902)
	w.client.InfoTimeout = 400 * time.Millisecond
	w.loader.on("media:Cancel01", loaderReply{Hold: make(chan struct{})})

	w.text(chat, "alice", "https://www.instagram.com/reel/Cancel01/")
	eventually(t, stubWait, "request in flight", func() bool { return w.loader.inflightNow() == 1 })

	start := time.Now()
	w.stopPool()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("StartPool needed %s to return with a handler in flight", elapsed)
	}

	eventually(t, stubWait, "in-flight request released by its timeout", func() bool { return w.loader.inflightNow() == 0 })
	eventually(t, stubWait, "user told about the failure", func() bool { return len(w.tg.sentTo(chat)) == 1 })
}

const oversizeBytes = 50*1024*1024 + 4096

func oversizeReelJSON(cdn, extra string) string {
	video := fmt.Sprintf("%s/v/big.mp4?size=%d%s", cdn, oversizeBytes, extra)
	return fmt.Sprintf(`{"shortcode":"BigVideo1","is_video":true,"url":"%[1]s/i/big.jpg","video_url":%[2]q,"caption":"c","owner":"bigowner","likes":1,"comments":1,"media":[{"is_video":true,"url":"%[1]s/i/big.jpg","video_url":%[2]q}]}`, cdn, video)
}

// A file whose declared size is over Telegram's 50 MB limit is refused from
// its headers: the bot must not pull 50 MB into memory to find that out.
func TestE2E_OversizedVideo_RefusedByDeclaredSize(t *testing.T) {
	w := newStubWorld(t)
	const chat = int64(-100903)
	w.loader.on("media:BigVideo1", loaderReply{Body: oversizeReelJSON(w.cdn.srv.URL, "")})

	w.text(chat, "alice", "https://www.instagram.com/reel/BigVideo1/")

	eventually(t, stubWait, "fallback message", func() bool { return len(w.tg.sentTo(chat)) == 1 })
	if got := w.tg.sentTo(chat)[0]; got.Method != "sendMessage" || !strings.Contains(got.Text, "@bigowner") {
		t.Errorf("unexpected fallback: %+v", got)
	}
	// The stub counts what the kernel took from it, which includes socket
	// buffers the bot never read; without the early refusal it is the whole file.
	if served := w.cdn.bytes.Load(); served > oversizeBytes/2 {
		t.Errorf("cdn served %d of %d bytes of an oversized file: the body was downloaded", served, oversizeBytes)
	}
}

// Without a declared size the 50 MB cap still holds while reading.
func TestE2E_OversizedVideo_UnknownSizeStillCapped(t *testing.T) {
	if testing.Short() {
		t.Skip("transfers 50 MB over loopback")
	}
	w := newStubWorld(t)
	const chat = int64(-100904)
	w.loader.on("media:BigVideo1", loaderReply{Body: oversizeReelJSON(w.cdn.srv.URL, "&nolen=1")})

	w.text(chat, "alice", "https://www.instagram.com/reel/BigVideo1/")

	eventually(t, 60*time.Second, "fallback message", func() bool { return len(w.tg.sentTo(chat)) == 1 })
	if got := w.tg.sentTo(chat)[0]; got.Method != "sendMessage" || !strings.Contains(got.Text, "@bigowner") {
		t.Errorf("unexpected fallback: %+v", got)
	}
}

func TestE2E_OversizedYtDlpVideo_RefusedByDeclaredSize(t *testing.T) {
	w := newStubWorld(t)
	const chat = int64(-100905)
	const link = "https://www.youtube.com/shorts/BigShort01"
	w.loader.on("video:"+link, loaderReply{VideoBytes: oversizeBytes})

	w.text(chat, "alice", link)

	eventually(t, stubWait, "error message", func() bool { return len(w.tg.sentTo(chat)) == 1 })
	if got := w.tg.sentTo(chat)[0]; !strings.Contains(got.Text, "Could not download this YouTube Short") {
		t.Errorf("unexpected reply: %+v", got)
	}
	if served := w.loader.videoBytes.Load(); served > oversizeBytes/2 {
		t.Errorf("instloader served %d of %d bytes of an oversized video: the body was downloaded", served, oversizeBytes)
	}
}

func TestE2E_YtDlpVideo_RepliesWithVideoAndText(t *testing.T) {
	w := newStubWorld(t)
	const chat = int64(-100906)
	const link = "https://www.facebook.com/reel/1234567890"
	w.loader.on("video:"+link, loaderReply{VideoTitle: "заголовок", VideoDesc: "опис відео"})

	msgID := w.text(chat, "alice", link)

	eventually(t, stubWait, "video reply", func() bool {
		return len(callsByMethod(w.tg.sentTo(chat), "sendVideo")) == 1
	})
	video := callsByMethod(w.tg.sentTo(chat), "sendVideo")[0]
	if video.ReplyTo != msgID || video.Caption != "опис відео" {
		t.Errorf("unexpected reply: reply_to=%d caption=%q", video.ReplyTo, video.Caption)
	}
	if len(video.Files) != 1 || video.Files[0].SHA != payloadSHA("video:"+link, stubDefaultBytes) {
		t.Errorf("uploaded file does not match the instloader payload")
	}
}
