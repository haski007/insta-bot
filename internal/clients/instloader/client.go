package instloader

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/haski007/insta-bot/internal/metrics"
)

type Client struct {
	BaseURL *url.URL
	// InfoTimeout bounds one /media, /story or /threads call, response body
	// included. Zero means DefaultInfoTimeout.
	InfoTimeout time.Duration
}

// DefaultInfoTimeout is the same bound the /video client uses. instloader
// answers within seconds when Instagram cooperates; without a bound a hung
// instloader would keep the handler goroutine waiting forever.
const DefaultInfoTimeout = 3 * time.Minute

func (c *Client) infoTimeout() time.Duration {
	if c.InfoTimeout > 0 {
		return c.InfoTimeout
	}
	return DefaultInfoTimeout
}

func NewClient(baseURL *url.URL) *Client {
	return &Client{
		BaseURL: baseURL,
	}
}

// MediaItem is one slide of a post (single image/video or carousel entry).
type MediaItem struct {
	IsVideo  bool   `json:"is_video"`
	URL      string `json:"url"`
	VideoURL string `json:"video_url"`
}

type PostInfo struct {
	Shortcode string      `json:"shortcode"`
	IsVideo   bool        `json:"is_video"`
	URL       string      `json:"url"`
	VideoURL  string      `json:"video_url"`
	Caption   string      `json:"caption"`
	Owner     string      `json:"owner"`
	Likes     int         `json:"likes"`
	Comments  int         `json:"comments"`
	Timestamp string      `json:"timestamp"`
	Media     []MediaItem `json:"media"`
}

// MediaItems returns carousel slides when present, otherwise a single item
// built from the legacy top-level url/video_url fields.
func (p PostInfo) MediaItems() []MediaItem {
	if len(p.Media) > 0 {
		return p.Media
	}
	if p.VideoURL == "" && p.URL == "" {
		return nil
	}
	return []MediaItem{{
		IsVideo:  p.IsVideo,
		URL:      p.URL,
		VideoURL: p.VideoURL,
	}}
}

func (c *Client) GetPostInfo(shortcode string) (PostInfo, error) {
	reqURL := *c.BaseURL
	reqURL.Path = "/media"
	reqURL.RawQuery = url.Values{
		"shortcode": {shortcode},
	}.Encode()
	return c.getMediaInfo(reqURL)
}

// GetStoryInfo fetches a single Instagram story by numeric media id.
func (c *Client) GetStoryInfo(mediaID, username string) (PostInfo, error) {
	reqURL := *c.BaseURL
	reqURL.Path = "/story"
	values := url.Values{
		"media_id": {mediaID},
	}
	if username != "" {
		values.Set("username", username)
	}
	reqURL.RawQuery = values.Encode()
	return c.getMediaInfo(reqURL)
}

// GetThreadsPost fetches a Threads post (or /share/ link). Text-only posts
// come back with an empty media list.
func (c *Client) GetThreadsPost(rawURL string) (PostInfo, error) {
	reqURL := *c.BaseURL
	reqURL.Path = "/threads"
	reqURL.RawQuery = url.Values{
		"url": {rawURL},
	}.Encode()
	return c.getMediaInfo(reqURL)
}

// Video is a video file downloaded by the instloader service via yt-dlp.
type Video struct {
	Title       string
	Description string
	Bytes       []byte
}

const maxVideoBytes = 50 * 1024 * 1024

var videoHTTPClient = &http.Client{Timeout: 3 * time.Minute}

// DownloadVideo downloads a video from any yt-dlp supported site (YouTube,
// Facebook, ...) as mp4, preferring resolutions up to maxHeight.
func (c *Client) DownloadVideo(rawURL string, maxHeight int) (video Video, err error) {
	start := time.Now()
	defer func() {
		metrics.ObserveExternal("instloader", "video", start, err)
	}()

	reqURL := *c.BaseURL
	reqURL.Path = "/video"
	values := url.Values{"url": {rawURL}}
	if maxHeight > 0 {
		values.Set("max_height", strconv.Itoa(maxHeight))
	}
	reqURL.RawQuery = values.Encode()

	resp, err := videoHTTPClient.Get(reqURL.String())
	if err != nil {
		return Video{}, fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	// instloader announces the file size, so an oversized video is refused
	// before its 50 MB are pulled into memory.
	if resp.StatusCode == http.StatusOK && resp.ContentLength > maxVideoBytes {
		return Video{}, fmt.Errorf("video exceeds telegram bot limit")
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxVideoBytes+1))
	if err != nil {
		return Video{}, fmt.Errorf("read body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return Video{}, fmt.Errorf("instloader http %d: %s", resp.StatusCode, string(body))
	}
	if len(body) > maxVideoBytes {
		return Video{}, fmt.Errorf("video exceeds telegram bot limit")
	}

	title, _ := url.QueryUnescape(resp.Header.Get("X-Video-Title"))
	description, _ := url.QueryUnescape(resp.Header.Get("X-Video-Description"))
	return Video{Title: title, Description: description, Bytes: body}, nil
}

func instloaderOperation(reqURL url.URL) string {
	switch op := strings.Trim(reqURL.Path, "/"); op {
	case "story", "threads":
		return op
	default:
		return "post"
	}
}

func (c *Client) getMediaInfo(reqURL url.URL) (info PostInfo, err error) {
	start := time.Now()
	defer func() {
		metrics.ObserveExternal("instloader", instloaderOperation(reqURL), start, err)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), c.infoTimeout())
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return PostInfo{}, fmt.Errorf("create request: %w", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return PostInfo{}, fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return PostInfo{}, fmt.Errorf("read body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return PostInfo{}, fmt.Errorf("instloader http %d: %s", resp.StatusCode, string(body))
	}

	var postInfo PostInfo
	if err := json.Unmarshal(body, &postInfo); err != nil {
		return PostInfo{}, fmt.Errorf("unmarshal post info: %w", err)
	}

	return postInfo, nil
}
