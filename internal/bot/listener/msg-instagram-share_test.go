package listener

import (
	"net/http"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestIsInstagramShareURL(t *testing.T) {
	cases := map[string]bool{
		"https://www.instagram.com/share/EMTE1gqfS":         true,
		"https://instagram.com/share/EMTE1gqfS/?igsh=abc":   true,
		"https://www.instagram.com/share/reel/BAbc123":      true,
		"https://www.instagram.com/share/p/BAbc123":         true,
		"https://www.instagram.com/share/":                  false,
		"https://www.instagram.com/reel/DhBttaGhUTW/":       false,
		"https://www.instagram.com/stories/share/123/":      false,
		"https://www.threads.com/share/EK24Et-xK":           false,
		"https://notinstagram.com/share/EMTE1gqfS":          false,
		"https://example.com/share/x?u=www.instagram.com/p": false,
	}
	for raw, want := range cases {
		if got := isInstagramShareURL(raw); got != want {
			t.Errorf("isInstagramShareURL(%q)=%v want %v", raw, got, want)
		}
	}
}

func TestResolveInstagramShareURL(t *testing.T) {
	const share = "https://www.instagram.com/share/EMTE1gqfS"
	const reel = "https://www.instagram.com/reel/DhBttaGhUTW/?gwpx=x"

	cases := []struct {
		name      string
		redirects map[string]string
		want      string
		wantErr   bool
	}{
		{"direct", map[string]string{share: reel}, reel, false},
		{"relative", map[string]string{share: "/p/DhCPWVAJWD6/"}, "https://www.instagram.com/p/DhCPWVAJWD6/", false},
		{"via another share url", map[string]string{share: share + "/", share + "/": reel}, reel, false},
		{"no redirect", nil, "", true},
		{"foreign host", map[string]string{share: "https://example.com/reel/abc/"}, "", true},
		{"login wall", map[string]string{share: "https://www.instagram.com/accounts/login/?next=/reel/abc/"}, "", true},
		{"loop", map[string]string{share: share}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				// Instagram answers browsers with a JS page instead of a redirect.
				if strings.Contains(r.UserAgent(), "Mozilla") {
					t.Errorf("browser User-Agent sent: %q", r.UserAgent())
				}
				if r.URL.Hostname() != "www.instagram.com" || !strings.HasPrefix(r.URL.Path, "/share/") {
					t.Errorf("unexpected request to %s", r.URL)
				}
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: r}
				if to, ok := tc.redirects[r.URL.String()]; ok {
					resp.StatusCode = http.StatusFound
					resp.Header.Set("Location", to)
				}
				return resp, nil
			})
			got, err := resolveInstagramShareURL(transport, share)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("got (%q, %v), want %q, wantErr=%v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestWithMessageTextKeepsOriginal(t *testing.T) {
	orig := tgbotapi.Update{Message: &tgbotapi.Message{MessageID: 7, Text: "old"}}
	got := withMessageText(orig, "new")
	if got.Message.Text != "new" || got.Message.MessageID != 7 || orig.Message.Text != "old" {
		t.Fatalf("got %+v, original %+v", got.Message, orig.Message)
	}
}
