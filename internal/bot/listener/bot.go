package listener

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	arcraiders "github.com/haski007/insta-bot/internal/clients/arc-raiders"
	"github.com/haski007/insta-bot/internal/clients/instloader"

	"github.com/haski007/insta-bot/internal/clients/chatgpt"
	"github.com/haski007/insta-bot/internal/clients/grok"
	"github.com/haski007/insta-bot/internal/clients/openrouter"

	"github.com/haski007/insta-bot/internal/clients/google"
	"github.com/haski007/insta-bot/internal/clients/tiktokapi"
	"github.com/haski007/insta-bot/internal/clients/twitter"
	"github.com/haski007/insta-bot/internal/storage"
	"github.com/sirupsen/logrus"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const (
	CSGOContext   = "csgo"
	PUBGContext   = "pubg"
	FinalsContext = "finals"

	PollContext  = "poll"
	UsersContext = "users"
)

type InstaBotService struct {
	bot              *tgbotapi.BotAPI
	tiktokApi        *tiktokapi.TikTokClient
	twitterApi       *twitter.Client
	instloaderApi    *instloader.Client
	calendar         google.Calendar
	updates          tgbotapi.UpdatesChannel
	storage          storage.Storage
	gpt              *chatgpt.Service
	grokSrv          *grok.Service
	openRouter       *openrouter.Service
	arcRaidersClient *arcraiders.Client

	ukraineAnglicismMaxInputRunes int
	ukraineAnglicismDelivery      string

	creatorID         int64
	captionCharsLimit int
	// Max video height requested from yt-dlp (YouTube Shorts, Facebook).
	videoMaxHeight atomic.Int64
	log            logrus.FieldLogger

	ctx context.Context

	// map[chat_id_to_stream][]chat_id_where_to_stream
	streamChats sync.Map
}

func NewInstaBotService(
	ctx context.Context,
	botApi *tgbotapi.BotAPI,
	instloaderApi *instloader.Client,
	creatorID int64,
	updatesChan tgbotapi.UpdatesChannel,
	captionCharsLimit int,
	tiktokApi *tiktokapi.TikTokClient,
	twitterApi *twitter.Client,
	videoMaxHeight int,
	storage storage.Storage,
	calendarSrv google.Calendar,
	gpt *chatgpt.Service,
	grokSrv *grok.Service,
	openRouter *openrouter.Service,
	arcRaidersClient *arcraiders.Client,
	ukraineAnglicismMaxInputRunes int,
	ukraineAnglicismDelivery string,
) *InstaBotService {
	srv := &InstaBotService{
		bot:                           botApi,
		instloaderApi:                 instloaderApi,
		creatorID:                     creatorID,
		updates:                       updatesChan,
		ctx:                           ctx,
		captionCharsLimit:             captionCharsLimit,
		tiktokApi:                     tiktokApi,
		twitterApi:                    twitterApi,
		storage:                       storage,
		calendar:                      calendarSrv,
		gpt:                           gpt,
		grokSrv:                       grokSrv,
		openRouter:                    openRouter,
		arcRaidersClient:              arcRaidersClient,
		ukraineAnglicismMaxInputRunes: ukraineAnglicismMaxInputRunes,
		ukraineAnglicismDelivery:      ukraineAnglicismDelivery,
	}
	if videoMaxHeight <= 0 {
		videoMaxHeight = 720
	}
	srv.videoMaxHeight.Store(int64(videoMaxHeight))
	return srv
}

func (rcv *InstaBotService) SetLogger(logger logrus.FieldLogger) *InstaBotService {
	rcv.log = logger.WithField("handler", "rcv")
	return rcv
}

func (rcv *InstaBotService) NotifyCreator(message string) error {
	if err := rcv.SendMessage(rcv.creatorID, message); err != nil {
		return fmt.Errorf("notify creator err: %w", err)
	}
	return nil
}

func (rcv *InstaBotService) StopPool(_ context.Context) error {
	if err := rcv.NotifyCreator("Bot got signal so it's shutting down..."); err != nil {
		return fmt.Errorf("notify creator err: %w", err)
	}
	rcv.bot.StopReceivingUpdates()
	return nil
}

func (rcv *InstaBotService) RunAfterFuncsPolls() error {
	polls, err := rcv.storage.GetAllPolls()
	if err != nil {
		return fmt.Errorf("get all polls from redis err: %w", err)
	}

	for _, poll := range polls {
		if poll.Time.After(time.Now()) {
			time.AfterFunc(poll.Time.Sub(time.Now()), func() {
				if err := rcv.SendMessage(poll.ChatID, "Here we go guys! "+poll.MeetLink); err != nil {
					rcv.log.WithError(err).Println("[afterFunc] send message")
					return
				}
			})
			rcv.log.WithField("starts_at", poll.Time.String()).
				Info("added afterFunc to send google meet")
		}

	}

	return nil
}
