package instloader

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func testClient(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return NewClient(base), srv
}

func TestGetPostInfo(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		wantErr   string
		wantItems int
	}{
		{"single video", 200, `{"shortcode":"abc","is_video":true,"url":"u","video_url":"v","media":[{"is_video":true,"url":"u","video_url":"v"}]}`, "", 1},
		{"legacy top-level fields", 200, `{"shortcode":"abc","is_video":false,"url":"u"}`, "", 1},
		{"carousel", 200, `{"shortcode":"abc","media":[{"url":"a"},{"url":"b"},{"is_video":true,"video_url":"c"}]}`, "", 3},
		{"null body has no media", 200, `null`, "", 0},
		{"rate limited", 429, `{"detail":"Please wait a few minutes"}`, "instloader http 429", 0},
		{"bad gateway", 502, `{"detail":"web api http 404"}`, "instloader http 502", 0},
		{"not json", 200, `<html>`, "unmarshal post info", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/media" || r.URL.Query().Get("shortcode") != "abc" {
					t.Errorf("unexpected request %s", r.URL)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			info, err := c.GetPostInfo("abc")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err=%v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := len(info.MediaItems()); got != tc.wantItems {
				t.Errorf("media items=%d want %d", got, tc.wantItems)
			}
		})
	}
}

// Real clock, shortened timeout: the request to a silent instloader is given up.
func TestGetPostInfo_TimesOut(t *testing.T) {
	release := make(chan struct{})
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(5 * time.Second): // without a client deadline: fail, do not hang
		}
	})
	defer close(release)
	c.InfoTimeout = 150 * time.Millisecond

	start := time.Now()
	_, err := c.GetPostInfo("abc")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v, want context deadline exceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("gave up after %s, want about 150ms", elapsed)
	}
}

// Virtual clock (testing/synctest): the production default is exercised at its
// real value without waiting three minutes. If the bound is ever removed, the
// bubble deadlocks and the test fails immediately instead of hanging.
func TestGetPostInfo_DefaultTimeout_VirtualClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		serverConn, clientConn := net.Pipe()
		transport := &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) { return clientConn, nil },
		}
		orig := http.DefaultTransport
		http.DefaultTransport = transport
		defer func() { http.DefaultTransport = orig }()

		// instloader stand-in: reads the request, never answers.
		go func() {
			_, _ = http.ReadRequest(bufio.NewReader(serverConn))
			_, _ = io.Copy(io.Discard, serverConn)
		}()

		base, _ := url.Parse("http://instloader.test:8003")
		c := NewClient(base)

		start := time.Now()
		_, err := c.GetPostInfo("abc")
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err=%v, want context deadline exceeded", err)
		}
		if elapsed != DefaultInfoTimeout {
			t.Errorf("gave up after %s of virtual time, want exactly %s", elapsed, DefaultInfoTimeout)
		}

		transport.CloseIdleConnections()
		_ = serverConn.Close()
	})
}

func TestDownloadVideo(t *testing.T) {
	t.Run("returns bytes and unescaped metadata", func(t *testing.T) {
		c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/video" || r.URL.Query().Get("max_height") != "720" {
				t.Errorf("unexpected request %s", r.URL)
			}
			w.Header().Set("X-Video-Title", url.QueryEscape("назва відео"))
			w.Header().Set("X-Video-Description", url.QueryEscape("опис"))
			_, _ = io.WriteString(w, "mp4-bytes")
		})
		v, err := c.DownloadVideo("https://example.test/v", 720)
		if err != nil {
			t.Fatal(err)
		}
		if string(v.Bytes) != "mp4-bytes" || v.Title != "назва відео" || v.Description != "опис" {
			t.Errorf("unexpected video: %q %q %q", v.Bytes, v.Title, v.Description)
		}
	})

	t.Run("error status carries the instloader message", func(t *testing.T) {
		c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"detail":"This video is age-restricted"}`)
		})
		_, err := c.DownloadVideo("https://example.test/v", 0)
		if err == nil || !strings.Contains(err.Error(), "age-restricted") {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("declared size over the limit is refused without reading the body", func(t *testing.T) {
		const total = maxVideoBytes + 1
		var written atomic.Int64
		c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(total))
			w.WriteHeader(http.StatusOK)
			chunk := make([]byte, 64*1024)
			for written.Load() < total {
				n, err := w.Write(chunk[:min(len(chunk), total-int(written.Load()))])
				written.Add(int64(n))
				if err != nil {
					return
				}
			}
		})
		_, err := c.DownloadVideo("https://example.test/big", 0)
		if err == nil || !strings.Contains(err.Error(), "exceeds telegram bot limit") {
			t.Fatalf("err=%v", err)
		}
		// Read without the early refusal, the whole body has left the server by
		// now; refused by its declared size, only socket buffers were filled.
		if got := written.Load(); got > total/2 {
			t.Errorf("server sent %d of %d bytes: the body was read before the refusal", got, total)
		}
	})
}
