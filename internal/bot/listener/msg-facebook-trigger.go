package listener

import (
	"net/url"
	"strings"

	"github.com/haski007/insta-bot/pkg/emoji"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func isFacebookVideoURL(text string) bool {
	return extractFacebookVideoURL(text) != ""
}

func extractFacebookVideoURL(text string) string {
	for _, raw := range exprFindURL.FindAllString(text, -1) {
		cleaned := strings.TrimRight(raw, ".,)!?]>")
		if isFacebookVideoLink(cleaned) {
			return cleaned
		}
	}
	return ""
}

func isFacebookVideoLink(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "fb.watch" {
		return strings.Trim(parsed.Path, "/") != ""
	}
	if host != "facebook.com" && !strings.HasSuffix(host, ".facebook.com") &&
		host != "fb.com" && !strings.HasSuffix(host, ".fb.com") {
		return false
	}
	path := strings.ToLower(parsed.Path)
	for _, marker := range []string{"/reel/", "/reels/", "/videos/", "/watch", "/share/v/", "/share/r/"} {
		if strings.Contains(path, marker) {
			return true
		}
	}
	return false
}

func (rcv *InstaBotService) msgFacebookTrigger(update tgbotapi.Update) {
	rawURL := extractFacebookVideoURL(update.Message.Text)
	if rawURL == "" {
		return
	}
	rcv.replyWithDownloadedVideo(update, rawURL, "facebook", "Could not download this Facebook video "+emoji.SadFace, true)
}
