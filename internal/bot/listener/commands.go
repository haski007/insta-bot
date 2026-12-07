package listener

import (
	"fmt"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// Keep in sync with the command switch in StartPool.
var publicCommands = []tgbotapi.BotCommand{
	{Command: "help", Description: "Розбудити бота"},
	{Command: "sum", Description: "Підсумок останніх N повідомлень: /sum <N> [питання]"},
	{Command: "purge_history", Description: "Очистити збережену історію чату"},

	{Command: "set_system_role", Description: "Задати системну роль GPT для чату: /set_system_role <роль>"},
	{Command: "drop_my_gpt", Description: "Скинути мою розмову з GPT"},
	{Command: "drop_my_grok", Description: "Скинути мою розмову з Grok"},

	{Command: "disable_loader", Description: "Вимкнути завантаження Instagram/TikTok/Shorts у чаті"},
	{Command: "enable_loader", Description: "Увімкнути завантаження Instagram/TikTok/Shorts у чаті"},

	{Command: "lets_play", Description: "Покликати гравців у CS:GO: /lets_play [HH:MM]"},
	{Command: "lets_play_pubg", Description: "Покликати гравців у PUBG"},
	{Command: "lets_play_finals", Description: "Покликати гравців у The Finals"},
	{Command: "list_players", Description: "Список зареєстрованих гравців"},
	{Command: "reg_csgo_players", Description: "Додати гравців CS:GO: /reg_csgo_players @user ..."},
	{Command: "purge_csgo_players", Description: "Очистити гравців CS:GO"},
	{Command: "reg_pubg_players", Description: "Додати гравців PUBG: /reg_pubg_players @user ..."},
	{Command: "purge_pubg_players", Description: "Очистити гравців PUBG"},
	{Command: "reg_finals_players", Description: "Додати гравців The Finals: /reg_finals_players @user ..."},
	{Command: "purge_finals_players", Description: "Очистити гравців The Finals"},
	{Command: "set_email", Description: "Прив'язати email до юзера: /set_email <username> <email>"},

	{Command: "sub_to_startup", Description: "Підписати чат на стартап-розсилку"},
	{Command: "unsub_to_startup", Description: "Відписати чат від стартап-розсилки"},
	{Command: "arc", Description: "Поточні події ARC Raiders"},
	{Command: "sub_arc_events", Description: "Підписати чат на події ARC Raiders"},
	{Command: "unsub_arc_events", Description: "Відписати чат від подій ARC Raiders"},
}

var creatorCommands = []tgbotapi.BotCommand{
	{Command: "ukraine_for_ukrainians", Description: "Увімкнути перевірку англіцизмів у чаті"},
	{Command: "unsub_ukraine_for_ukrainians", Description: "Вимкнути перевірку англіцизмів у чаті"},
	{Command: "ignore", Description: "Не перевіряти англіцизми юзера: /ignore @нікнейм"},
	{Command: "unignore", Description: "Знову перевіряти англіцизми юзера: /unignore @нікнейм"},
	{Command: "fuck", Description: "Ставити 💩 на повідомлення юзера: /fuck @username"},
	{Command: "unfuck", Description: "Прибрати юзера з 💩-списку: /unfuck @username"},
	{Command: "spam", Description: "Заспамити повідомленням: /spam <N> ..."},
	{Command: "w", Description: "Написати в інший чат від бота: /w <chat_id> [текст]"},
	{Command: "stream_chat", Description: "Пересилати повідомлення чату сюди: /stream_chat <chat_id>"},
	{Command: "stop_stream_chat", Description: "Зупинити пересилання: /stop_stream_chat <chat_id>"},
	{Command: "get_streams", Description: "Які чати пересилаються сюди"},
	{Command: "set_quality", Description: "Максимальна якість YouTube: /set_quality <N>"},
	{Command: "test", Description: "Тестовий інвойс"},
}

// allCommands is the menu shown in every chat. Telegram has no scope for
// "this user in every chat", so creator-only commands have to live in the
// shared menu for their hints to show up in groups. Handlers still reject
// anyone who is not the creator.
func allCommands() []tgbotapi.BotCommand {
	all := make([]tgbotapi.BotCommand, 0, len(publicCommands)+len(creatorCommands))
	all = append(all, publicCommands...)
	all = append(all, creatorCommands...)
	return all
}

// RegisterCommands publishes the command hints shown in Telegram's "/" menu.
// The narrowest scope that has a list wins, so the same full list is set on
// the default scope and on the group, private, and creator-chat scopes.
func (rcv *InstaBotService) RegisterCommands() error {
	commands := allCommands()
	scopes := []struct {
		name   string
		config tgbotapi.SetMyCommandsConfig
	}{
		{name: "default", config: tgbotapi.NewSetMyCommands(commands...)},
		{name: "all private chats", config: tgbotapi.NewSetMyCommandsWithScope(tgbotapi.NewBotCommandScopeAllPrivateChats(), commands...)},
		{name: "all group chats", config: tgbotapi.NewSetMyCommandsWithScope(tgbotapi.NewBotCommandScopeAllGroupChats(), commands...)},
		{name: "all chat administrators", config: tgbotapi.NewSetMyCommandsWithScope(tgbotapi.NewBotCommandScopeAllChatAdministrators(), commands...)},
		{name: "creator chat", config: tgbotapi.NewSetMyCommandsWithScope(tgbotapi.NewBotCommandScopeChat(rcv.creatorID), commands...)},
	}
	for _, scope := range scopes {
		if _, err := rcv.bot.Request(scope.config); err != nil {
			return fmt.Errorf("set %s commands: %w", scope.name, err)
		}
	}
	return nil
}
