package listener

import (
	"net/url"
	"strings"

	"github.com/haski007/insta-bot/pkg/emoji"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func isThreadsURL(text string) bool {
	return extractThreadsURL(text) != ""
}

// extractThreadsURL returns the first threads.net / threads.com post or
// /share/ link in text.
func extractThreadsURL(text string) string {
	for _, raw := range exprFindURL.FindAllString(text, -1) {
		cleaned := strings.TrimRight(raw, ".,)!?]>")
		parsed, err := url.Parse(cleaned)
		if err != nil {
			continue
		}
		host := strings.ToLower(parsed.Hostname())
		if host != "threads.net" && !strings.HasSuffix(host, ".threads.net") &&
			host != "threads.com" && !strings.HasSuffix(host, ".threads.com") {
			continue
		}
		if strings.Contains(parsed.Path, "/post/") || strings.HasPrefix(parsed.Path, "/share/") {
			return cleaned
		}
	}
	return ""
}

func (rcv *InstaBotService) msgThreadsTrigger(update tgbotapi.Update) {
	chatID := update.Message.Chat.ID
	messageID := update.Message.MessageID
	rawURL := extractThreadsURL(update.Message.Text)
	if rawURL == "" {
		return
	}

	post, err := rcv.instloaderApi.GetThreadsPost(rawURL)
	if err != nil {
		rcv.log.WithError(err).Error("[msgThreadsTrigger] get threads post")
		rcv.SendError(chatID, "Could not download this Threads post "+emoji.SadFace)
		return
	}

	items := usableMediaItems(post.MediaItems())
	rcv.log.Infof("[msgThreadsTrigger] sending threads @%s %s (%d item(s))", post.Owner, post.Shortcode, len(items))
	if err := rcv.sendPostWithText(chatID, messageID, items, post.Caption); err != nil {
		rcv.log.WithError(err).Error("[msgThreadsTrigger] send media")
		rcv.SendError(chatID, ErrInternalServerError)
	}
}
