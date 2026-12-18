package listener

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/haski007/insta-bot/internal/metrics"
	"github.com/haski007/insta-bot/pkg/emoji"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const (
	// Instagram redirects share links only for non-browser clients; a browser
	// User-Agent gets a 200 page that navigates with JS.
	instagramShareUserAgent    = "Go-http-client/2.0"
	instagramShareMaxRedirects = 5
)

func isInstagramHost(host string) bool {
	host = strings.ToLower(host)
	return host == "instagram.com" || strings.HasSuffix(host, ".instagram.com")
}

// isInstagramShareURL matches instagram.com/share/ID and the typed
// /share/reel/ID and /share/p/ID forms. ID is not a post shortcode.
func isInstagramShareURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil || !isInstagramHost(parsed.Hostname()) {
		return false
	}
	id, ok := strings.CutPrefix(parsed.Path, "/share/")
	return ok && strings.Trim(id, "/") != ""
}

// resolveInstagramShareURL returns the post, reel or story URL behind a share link.
func resolveInstagramShareURL(transport http.RoundTripper, shareURL string) (string, error) {
	client := &http.Client{
		Transport: transport,
		Timeout:   20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	current := shareURL
	for i := 0; i < instagramShareMaxRedirects; i++ {
		req, err := http.NewRequest(http.MethodGet, current, nil)
		if err != nil {
			return "", fmt.Errorf("create request: %w", err)
		}
		req.Header.Set("User-Agent", instagramShareUserAgent)

		resp, err := client.Do(req)
		if err != nil {
			return "", fmt.Errorf("do request: %w", err)
		}
		resp.Body.Close()

		target, err := resp.Location()
		if err != nil {
			return "", fmt.Errorf("share link did not redirect (http %d)", resp.StatusCode)
		}
		if !isInstagramHost(target.Hostname()) {
			return "", fmt.Errorf("share link redirects to foreign host %q", target.Hostname())
		}
		if strings.HasPrefix(target.Path, "/accounts/") {
			return "", fmt.Errorf("share link redirects to login")
		}
		current = target.String()
		if !isInstagramShareURL(current) {
			return current, nil
		}
	}
	return "", fmt.Errorf("too many redirects")
}

// withMessageText returns update with a copied message holding text; the
// original message is concurrently read by the history saver.
func withMessageText(update tgbotapi.Update, text string) tgbotapi.Update {
	msg := *update.Message
	msg.Text = text
	update.Message = &msg
	return update
}

func (rcv *InstaBotService) msgInstagramShareTrigger(update tgbotapi.Update) {
	shareURL := exprFindURL.FindString(update.Message.Text)

	resolved, err := resolveInstagramShareURL(http.DefaultTransport, shareURL)
	if err != nil {
		rcv.log.WithError(err).Errorf("[msgInstagramShareTrigger] resolve %s", shareURL)
		rcv.SendError(update.Message.Chat.ID, "Could not open this Instagram share link "+emoji.SadFace)
		return
	}
	rcv.log.Infof("[msgInstagramShareTrigger] resolved %s -> %s", shareURL, resolved)

	update = withMessageText(update, resolved)
	switch {
	case strings.Contains(resolved, "/stories/"):
		rcv.msgStoriesTrigger(update)
	case strings.Contains(resolved, postSubstring), strings.Contains(resolved, reelSubstring):
		rcv.msgInstagramTrigger(update)
	default:
		metrics.IncRoute("instagram_unsupported")
		rcv.log.Infof("Ignore unsupported instagram url: %s", resolved)
	}
}
