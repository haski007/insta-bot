package listener

import (
	"errors"
	"testing"
)

func TestExtractTweetID(t *testing.T) {
	cases := map[string]string{
		"https://x.com/Austen/status/2114751727924879587":                   "2114751727924879587",
		"look https://x.com/fjxr_/status/2117141945399058694?a=Hk&s=19 lol": "2117141945399058694",
		"https://twitter.com/user/status/123/photo/1":                       "123",
		"https://mobile.twitter.com/i/status/456.":                          "456",
		"https://x.com/user":                                                "",
		"https://x.com/user/status/notanid":                                 "",
		"https://example.com/user/status/123":                               "",
		"https://notx.com/user/status/123":                                  "",
	}
	for text, want := range cases {
		if got := extractTweetID(text); got != want {
			t.Errorf("extractTweetID(%q)=%q want %q", text, got, want)
		}
	}
}

func TestExtractThreadsURL(t *testing.T) {
	cases := map[string]string{
		"https://www.threads.com/share/BCN8i2GXmb/":                   "https://www.threads.com/share/BCN8i2GXmb/",
		"див https://www.threads.net/@zuck/post/C8f0oeMuBkm?xmt=abc!": "https://www.threads.net/@zuck/post/C8f0oeMuBkm?xmt=abc",
		"https://threads.com/@zuck/post/C8f0oeMuBkm":                  "https://threads.com/@zuck/post/C8f0oeMuBkm",
		"https://www.threads.com/@zuck":                               "",
		"https://example.com/share/abc":                               "",
	}
	for text, want := range cases {
		if got := extractThreadsURL(text); got != want {
			t.Errorf("extractThreadsURL(%q)=%q want %q", text, got, want)
		}
	}
}

func TestTruncateUTF16(t *testing.T) {
	cases := []struct {
		in    string
		limit int
		want  string
	}{
		{"привіт", 10, "привіт"},
		{"привіт", 6, "привіт"},
		{"привіт", 4, "при…"},
		{"a😀b", 4, "a😀b"},
		{"a😀bc", 4, "a😀…"},
		{"😀😀", 3, "😀…"},
	}
	for _, tc := range cases {
		got := truncateUTF16(tc.in, tc.limit)
		if got != tc.want {
			t.Errorf("truncateUTF16(%q, %d)=%q want %q", tc.in, tc.limit, got, tc.want)
		}
		if utf16Len(got) > tc.limit {
			t.Errorf("truncateUTF16(%q, %d) exceeds limit: %d", tc.in, tc.limit, utf16Len(got))
		}
	}
}

func TestIsFacebookVideoLink(t *testing.T) {
	cases := map[string]bool{
		"https://www.facebook.com/reel/1255935302298498":              true,
		"https://www.facebook.com/watch/?v=10155278547321729":         true,
		"https://www.facebook.com/facebook/videos/10153231379946729/": true,
		"https://m.facebook.com/share/v/1AbCdEf/":                     true,
		"https://www.facebook.com/share/r/1AbCdEf/":                   true,
		"https://fb.watch/abc123/":                                    true,
		"https://fb.watch/":                                           false,
		"https://www.facebook.com/somepage":                           false,
		"https://www.facebook.com/share/p/1AbCdEf/":                   false,
		"https://notfacebook.com/reel/1":                              false,
	}
	for raw, want := range cases {
		if got := isFacebookVideoLink(raw); got != want {
			t.Errorf("isFacebookVideoLink(%q)=%v want %v", raw, got, want)
		}
	}
}

func TestIsAuthRequiredVideoError(t *testing.T) {
	cases := map[string]bool{
		`instloader http 502: {"detail":"ERROR: [facebook] 1915751909391792: This video is age-restricted and requires authentication."}`: true,
		`instloader http 502: {"detail":"ERROR: [youtube] x: Sign in to confirm you're not a bot"}`:                                       false,
		`instloader http 502: {"detail":"no file downloaded"}`:                                                                            false,
	}
	for msg, want := range cases {
		if got := isAuthRequiredVideoError(errors.New(msg)); got != want {
			t.Errorf("isAuthRequiredVideoError(%q) = %v, want %v", msg, got, want)
		}
	}
	if isAuthRequiredVideoError(nil) {
		t.Error("nil error must not be auth-required")
	}
}
