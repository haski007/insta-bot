package listener

import "testing"

func TestExtractShortcode(t *testing.T) {
	cases := []struct {
		url     string
		want    string
		wantErr bool
	}{
		{"https://www.instagram.com/reel/DhBttaGhUTW/", "DhBttaGhUTW", false},
		{"https://www.instagram.com/reel/DhBttaGhUTW", "DhBttaGhUTW", false},
		{"https://www.instagram.com/p/Cyf8L7GoPCQ/?img_index=1", "Cyf8L7GoPCQ", false},
		{"https://instagram.com/p/a-b_c/#frag", "a-b_c", false},
		{"https://www.instagram.com/someuser/reel/DhBttaGhUTW/", "DhBttaGhUTW", false},
		{"https://www.instagram.com/p/Cyf8L7GoPCQ/c/17900112233/", "Cyf8L7GoPCQ", false},
		{"https://www.instagram.com/reel/DhBttaGhUTW/.", "DhBttaGhUTW", false},
		{"https://www.instagram.com/reel/DhBttaGhUTW.", "DhBttaGhUTW", false},
		{"https://www.instagram.com/reel/DhBttaGhUTW/)", "DhBttaGhUTW", false},
		// links that resolved before the shortcode check existed must still resolve
		{"https://www.instagram.com/reel/DhBttaGhUTW/?igsh=abc#x%", "DhBttaGhUTW", false},
		{"https://www.instagram.com/reel/DhBttaGhUTW/\x7f", "DhBttaGhUTW", false},
		{"https://www.instagram.com/p//Cyf8L7GoPCQ/", "Cyf8L7GoPCQ", false},
		{"https://www.instagram.com/reel/p/Cyf8L7GoPCQ/", "Cyf8L7GoPCQ", false},
		{"https://www.instagram.com/p/reel/DhBttaGhUTW/", "DhBttaGhUTW", false},
		{"https://www.instagram.com/reel/DhBttaGhUTW\"", "DhBttaGhUTW", false},
		{"https://www.instagram.com/reel/DhBttaGhUTW;", "DhBttaGhUTW", false},
		{"https://www.instagram.com/reel/DhBttaGhUTW»", "DhBttaGhUTW", false},
		{"https://www.instagram.com/reel/DhBttaGhUTW\u200b", "DhBttaGhUTW", false},
		{"https://www.instagram.com/p/", "", true},
		{"https://www.instagram.com/reel/.", "", true},
		{"https://www.instagram.com/reel/abc!def/", "", true},
		{"https://www.instagram.com/p/%20/", "", true},
		{"https://www.instagram.com/explore/", "", true},
		{"https://www.instagram.com/p/%zz/", "", true},
	}
	for _, tc := range cases {
		got, err := extractShortcode(tc.url)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("extractShortcode(%q) = (%q, %v), want (%q, wantErr=%v)", tc.url, got, err, tc.want, tc.wantErr)
		}
	}
}
