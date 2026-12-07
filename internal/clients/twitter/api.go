package twitter

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/haski007/insta-bot/internal/metrics"
)

const (
	userAgent      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"
	defaultAPIBase = "https://api.fxtwitter.com"
)

type Client struct {
	apiBase string
	http    *http.Client
}

func New() *Client {
	return &Client{
		apiBase: defaultAPIBase,
		http:    &http.Client{Timeout: 20 * time.Second},
	}
}

// MediaItem is one photo, video or gif (served as mp4) attached to a tweet.
type MediaItem struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

func (m MediaItem) IsVideo() bool {
	return m.Type == "video" || m.Type == "gif"
}

type Tweet struct {
	ID     string
	Text   string
	Author string
	Media  []MediaItem
}

type apiResponse struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Tweet   *struct {
		ID     string `json:"id"`
		Text   string `json:"text"`
		Author struct {
			ScreenName string `json:"screen_name"`
		} `json:"author"`
		Media *struct {
			All []MediaItem `json:"all"`
		} `json:"media"`
	} `json:"tweet"`
}

func (rcv *Client) GetTweet(statusID string) (tweet *Tweet, err error) {
	start := time.Now()
	defer func() {
		metrics.ObserveExternal("twitter", "get_media", start, err)
	}()

	statusID = strings.TrimSpace(statusID)
	if statusID == "" {
		return nil, fmt.Errorf("empty tweet id")
	}

	req, err := http.NewRequest(http.MethodGet, rcv.apiBase+"/status/"+statusID, nil)
	if err != nil {
		return nil, fmt.Errorf("new twitter api request: %w", err)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := rcv.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("twitter api request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read twitter api response: %w", err)
	}

	var payload apiResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("twitter api http %d: decode response: %w", resp.StatusCode, err)
	}
	if resp.StatusCode != http.StatusOK || payload.Tweet == nil {
		return nil, fmt.Errorf("twitter api http %d: %s", resp.StatusCode, payload.Message)
	}

	tweet = &Tweet{
		ID:     payload.Tweet.ID,
		Text:   payload.Tweet.Text,
		Author: payload.Tweet.Author.ScreenName,
	}
	if payload.Tweet.Media != nil {
		for _, m := range payload.Tweet.Media.All {
			if m.URL != "" {
				tweet.Media = append(tweet.Media, m)
			}
		}
	}
	return tweet, nil
}
