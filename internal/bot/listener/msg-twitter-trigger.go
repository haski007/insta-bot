package listener

import (
	"net/url"
	"strings"

	"github.com/haski007/insta-bot/internal/clients/instloader"
	"github.com/haski007/insta-bot/internal/clients/twitter"
	"github.com/haski007/insta-bot/pkg/emoji"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func isTwitterStatusURL(text string) bool {
	return extractTweetID(text) != ""
}

// extractTweetID returns the status id of the first x.com / twitter.com
// status link in text.
func extractTweetID(text string) string {
	for _, raw := range exprFindURL.FindAllString(text, -1) {
		parsed, err := url.Parse(strings.TrimRight(raw, ".,)!?]>"))
		if err != nil {
			continue
		}
		host := strings.ToLower(parsed.Hostname())
		if host != "x.com" && !strings.HasSuffix(host, ".x.com") &&
			host != "twitter.com" && !strings.HasSuffix(host, ".twitter.com") {
			continue
		}
		parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
		for i := 0; i+1 < len(parts); i++ {
			if parts[i] == "status" && isDigits(parts[i+1]) {
				return parts[i+1]
			}
		}
	}
	return ""
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func tweetMediaItems(tweet *twitter.Tweet) []instloader.MediaItem {
	items := make([]instloader.MediaItem, 0, len(tweet.Media))
	for _, m := range tweet.Media {
		if m.IsVideo() {
			items = append(items, instloader.MediaItem{IsVideo: true, VideoURL: m.URL})
		} else {
			items = append(items, instloader.MediaItem{URL: m.URL})
		}
	}
	return usableMediaItems(items)
}

func (rcv *InstaBotService) msgTwitterTrigger(update tgbotapi.Update) {
	chatID := update.Message.Chat.ID
	messageID := update.Message.MessageID
	tweetID := extractTweetID(update.Message.Text)
	if tweetID == "" {
		return
	}

	tweet, err := rcv.twitterApi.GetTweet(tweetID)
	if err != nil {
		rcv.log.WithError(err).Error("[msgTwitterTrigger] get tweet")
		rcv.SendError(chatID, "Could not download this tweet "+emoji.SadFace)
		return
	}

	items := tweetMediaItems(tweet)
	rcv.log.Infof("[msgTwitterTrigger] sending tweet @%s id=%s (%d item(s))", tweet.Author, tweet.ID, len(items))
	if err := rcv.sendPostWithText(chatID, messageID, items, tweet.Text); err != nil {
		rcv.log.WithError(err).Error("[msgTwitterTrigger] send media")
		rcv.SendError(chatID, ErrInternalServerError)
	}
}
