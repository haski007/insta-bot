package listener

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/haski007/insta-bot/internal/metrics"
	"github.com/haski007/insta-bot/pkg/emoji"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func isYouTubeShortsURL(text string) bool {
	return extractYouTubeShortsURL(text) != ""
}

func extractYouTubeShortsURL(text string) string {
	for _, raw := range exprFindURL.FindAllString(text, -1) {
		cleaned := strings.TrimRight(raw, ".,)!?]>")
		if isYouTubeShortsLink(cleaned) {
			return cleaned
		}
	}
	return ""
}

func isYouTubeShortsLink(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "youtube.com" && !strings.HasSuffix(host, ".youtube.com") {
		return false
	}
	path := strings.ToLower(parsed.Path)
	return strings.Contains(path, "/shorts/")
}

func (rcv *InstaBotService) msgYoutubeShortsTrigger(update tgbotapi.Update) {
	rawURL := extractYouTubeShortsURL(update.Message.Text)
	if rawURL == "" {
		return
	}
	rcv.replyWithDownloadedVideo(update, rawURL, "youtube", "Could not download this YouTube Short "+emoji.SadFace, false)
}

// replyWithDownloadedVideo downloads a video through the instloader yt-dlp
// endpoint and replies with it, plus the post description when withText is set.
func (rcv *InstaBotService) replyWithDownloadedVideo(update tgbotapi.Update, rawURL, source, failText string, withText bool) {
	chatID := update.Message.Chat.ID
	messageID := update.Message.MessageID

	start := time.Now()
	video, err := rcv.instloaderApi.DownloadVideo(rawURL, int(rcv.videoMaxHeight.Load()))
	metrics.ObserveMediaDownload(source, start, err)
	if err != nil {
		rcv.log.WithError(err).Errorf("[%s video] download %s", source, rawURL)
		if isAuthRequiredVideoError(err) {
			failText += "\nThe video is age-restricted (18+) or private, so it needs a logged-in account."
		}
		rcv.SendError(chatID, failText)
		return
	}

	rcv.log.Infof("[%s video] sending %q (%d bytes)", source, video.Title, len(video.Bytes))
	videoConfig := tgbotapi.NewVideo(chatID, tgbotapi.FileBytes{
		Name:  fmt.Sprintf("video_%d.mp4", time.Now().UnixNano()),
		Bytes: video.Bytes,
	})
	videoConfig.ReplyToMessageID = messageID
	videoConfig.SupportsStreaming = true

	text := ""
	if withText {
		text = strings.TrimSpace(video.Description)
	}
	if utf16Len(text) <= telegramCaptionLimit {
		videoConfig.Caption = text
	}
	if err := rcv.ReplyVideo(chatID, messageID, videoConfig, videoConfig.Caption); err != nil {
		rcv.log.WithError(err).Errorf("[%s video] send video", source)
		rcv.SendError(chatID, ErrInternalServerError)
		return
	}
	if videoConfig.Caption == "" && text != "" {
		if err := rcv.ReplyPlain(chatID, messageID, truncateUTF16(text, telegramMessageLimit)); err != nil {
			rcv.log.WithError(err).Errorf("[%s video] send text", source)
		}
	}
}

// isAuthRequiredVideoError reports whether yt-dlp refused the video because it
// is only shown to logged-in users (e.g. 18+ Facebook reels).
func isAuthRequiredVideoError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{"age-restricted", "requires authentication", "login required"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}
