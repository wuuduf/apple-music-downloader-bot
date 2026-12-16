package app

import (
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/wuuduf/applemusic-telegram-bot/utils/structs"
)

type guessAccess struct {
	privateOpen bool
	groupOpen   bool
	configured  map[int64]bool
	overrides   map[int64]bool
}

func newGuessAccess(cfg structs.ConfigSet) guessAccess {
	access := guessAccess{
		privateOpen: cfg.TelegramGuessPrivateWhitelistEnabled != nil && !*cfg.TelegramGuessPrivateWhitelistEnabled,
		groupOpen:   cfg.TelegramGuessGroupWhitelistEnabled != nil && !*cfg.TelegramGuessGroupWhitelistEnabled,
		configured:  make(map[int64]bool),
	}
	for _, id := range cfg.TelegramGuessPrivateUserIDs {
		if id > 0 {
			access.configured[id] = true
		}
	}
	for _, id := range cfg.TelegramGuessGroupChatIDs {
		if id < 0 {
			access.configured[id] = true
		}
	}
	return access
}

func guessAccessID(chat Chat, userID int64) int64 {
	if userID <= 0 {
		return 0
	}
	switch chat.Type {
	case "private":
		if chat.ID > 0 {
			return userID
		}
	case "group", "supergroup":
		if chat.ID < 0 {
			return chat.ID
		}
	}
	return 0
}

func (access guessAccess) listed(id int64) bool {
	if allowed, ok := access.overrides[id]; ok {
		return allowed
	}
	return access.configured[id]
}

func (access guessAccess) allows(id int64) bool {
	return id != 0 && (access.listed(id) || id > 0 && access.privateOpen || id < 0 && access.groupOpen)
}

func (bot *TelegramBot) canGuess(chat Chat, userID int64) bool {
	if !guessEnabled() || !bot.isAllowedChat(chat.ID) || !bot.isAllowedUser(userID) {
		return false
	}
	bot.guess.mu.Lock()
	defer bot.guess.mu.Unlock()
	return bot.guess.access.allows(guessAccessID(chat, userID))
}

func (bot *TelegramBot) guessDenied(chat Chat, userID int64) string {
	lang := bot.getChatLanguage(chat.ID)
	id := guessAccessID(chat, userID)
	if id == 0 {
		return guessText(lang, "猜歌仅支持私聊、群组和超级群。", "Use a private chat, group or supergroup to play.")
	}
	if id < 0 {
		if bot.isAdminUser(userID) {
			return guessText(lang, "本群未获准猜歌。发送 /guess allow group 可将本群加入白名单。", "This group is not approved. Send /guess allow group to add it.")
		}
		return guessText(lang, "本群尚未加入猜歌群聊白名单，请联系 Bot 管理员。", "This group is not on the game's group allowlist. Contact a bot admin.")
	}
	if bot.isAdminUser(userID) {
		return guessText(lang, "你尚未开通私聊猜歌。发送 /guess allow private 可将自己加入白名单。", "Send /guess allow private to approve your private chat.")
	}
	return guessText(lang, "你尚未加入猜歌私聊白名单。可用 /amwhoami 查看用户 ID 并联系 Bot 管理员。", "You are not on the game's private allowlist. Use /amwhoami to find your user ID and contact a bot admin.")
}

func (manager *guessManager) snapshotAccess() map[int64]bool {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return maps.Clone(manager.access.overrides)
}

func (bot *TelegramBot) setGuessAccess(id int64, allow bool) error {
	if id == 0 || bot.store == nil && strings.TrimSpace(bot.stateFile) == "" {
		return errors.New("invalid guess access target or missing state storage")
	}
	bot.stateMu.Lock()
	defer bot.stateMu.Unlock()
	manager := &bot.guess
	manager.mu.Lock()
	listed, configured := manager.access.listed(id), manager.access.configured[id]
	_, overridden := manager.access.overrides[id]
	manager.mu.Unlock()
	// A YAML change can make an older override redundant. Confirming the
	// configured value should clear it so future config edits take effect.
	if listed == allow && (!overridden || configured != allow) {
		return nil
	}
	state := bot.buildRuntimeStateSnapshot()
	if configured == allow {
		delete(state.GuessAccessOverrides, id)
	} else {
		if state.GuessAccessOverrides == nil {
			state.GuessAccessOverrides = make(map[int64]bool)
		}
		state.GuessAccessOverrides[id] = allow
	}
	if err := bot.writeRuntimeState(state); err != nil {
		return err
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	manager.access.overrides = state.GuessAccessOverrides
	if !manager.access.allows(id) {
		for _, game := range manager.games {
			if game.accessID == id {
				game.revoke()
			}
		}
	}
	return nil
}

func (manager *guessManager) accessSummary(lang string) string {
	manager.mu.Lock()
	access := manager.access
	manager.mu.Unlock()
	effective := make(map[int64]bool, len(access.configured)+len(access.overrides))
	maps.Copy(effective, access.configured)
	maps.Copy(effective, access.overrides)
	var users, groups int
	for id, listed := range effective {
		if !listed {
			continue
		}
		if id > 0 {
			users++
		} else if id < 0 {
			groups++
		}
	}
	status := func(open bool) string {
		if open {
			return guessText(lang, "关闭", "off")
		}
		return guessText(lang, "开启", "on")
	}
	return fmt.Sprintf(guessText(lang, "猜歌白名单\n私聊 · %s · %d 人\n群聊 · %s · %d 个群", "Game allowlists\nPrivate · %s · %d users\nGroups · %s · %d groups"),
		status(access.privateOpen), users, status(access.groupOpen), groups)
}

func guessAdminTarget(chat Chat, userID int64, args []string) int64 {
	if len(args) < 1 || len(args) > 2 {
		return 0
	}
	target := guessAccessID(chat, userID)
	if len(args) == 2 {
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return 0
		}
		target = id
	}
	scope := strings.ToLower(args[0])
	if scope == "private" && target > 0 || scope == "group" && target < 0 {
		return target
	}
	return 0
}

func (bot *TelegramBot) guessAccessCommand(chat Chat, userID int64, args []string) string {
	lang := bot.getChatLanguage(chat.ID)
	if !bot.isAdminUser(userID) || !bot.isAllowedChat(chat.ID) || guessAccessID(chat, userID) == 0 {
		return guessText(lang, "只有 Bot 管理员可以管理猜歌白名单。", "Only bot admins can manage game allowlists.")
	}
	usage := guessText(lang, "用 /guess allow 加入，用 /guess remove 移除，或用 /guess access 查询。\n私聊用户示例 /guess allow private 123456\n群聊示例 /guess allow group -100123456\n在目标聊天里操作时可省略 ID。",
		"Use /guess allow to add, /guess remove to revoke or /guess access to check.\nPrivate user · /guess allow private 123456\nGroup · /guess allow group -100123456\nOmit the ID in the target chat.")
	if len(args) == 0 {
		return usage
	}
	action := strings.ToLower(args[0])
	if action == "access" && len(args) == 1 {
		return bot.guess.accessSummary(lang) + "\n\n" + usage
	}
	id := guessAdminTarget(chat, userID, args[1:])
	if id == 0 {
		return usage
	}
	if action == "allow" || action == "remove" {
		if err := bot.setGuessAccess(id, action == "allow"); err != nil {
			logErrorf("guess access save failed: %v", bot.sanitizeTelegramErr(err))
			return guessText(lang, "保存失败，猜歌白名单未变更。", "Could not save the game allowlist. No changes were applied.")
		}
	}
	bot.guess.mu.Lock()
	listed, allowed := bot.guess.access.listed(id), bot.guess.access.allows(id)
	bot.guess.mu.Unlock()
	label := guessText(lang, "猜歌私聊白名单", "Game private allowlist")
	if id < 0 {
		label = guessText(lang, "猜歌群聊白名单", "Game group allowlist")
	}
	status := guessText(lang, "不在名单内", "not listed")
	if listed {
		status = guessText(lang, "已在名单内", "listed")
	} else if allowed {
		status = guessText(lang, "不在名单内。该白名单当前关闭。", "not listed. This allowlist is off.")
	}
	return fmt.Sprintf("%s · %d · %s", label, id, status)
}
