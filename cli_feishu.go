package main

import (
	"log"
	"path/filepath"

	"multi-agent-desktop/internal/clitui"
	"multi-agent-desktop/internal/config"
	"multi-agent-desktop/internal/feishu"
)

// startCLIFeishu 让终端在拿到长连接时自己查、自己回。
//
// 和桌面用同一套 feishuRuntimeHooks。锁被别的进程占着就不拨号，
// 避免两个进程各回一遍。先启动的那个回答。
func startCLIFeishu(api *API, h *headlessIO) func() {
	noop := func() {}
	if h == nil || api == nil || api.settings == nil {
		return noop
	}
	settings := api.settings
	if !feishuConfigured(settings) {
		h.feishuOff = "还没配飞书应用。先在桌面端填 App ID / App Secret，或设置 FEISHU_APP_ID / FEISHU_APP_SECRET。"
		return noop
	}
	holder, err := feishu.AcquireHub(feishu.DefaultLockPath())
	if err != nil {
		h.feishuOff = err.Error() + "。飞书由先启动的那个进程回答，这边不重复接。"
		log.Printf("feishu(cli): %v", err)
		return noop
	}
	// 用户令牌会自动过期。终端接上后刷新结果同样要写回配置，
	// 否则终端跑一轮之后桌面再启动就只剩过期令牌。
	botRefresher = func(botID, access, refresh string, expire int64) {
		for _, b := range settings.Get().FeishuBots {
			if b.ID != botID {
				continue
			}
			b.UserAccess, b.UserRefresh, b.UserExpire = access, refresh, expire
			if _, err := settings.SaveFeishuBot(b); err != nil {
				log.Printf("feishu user token: 保存失败 %v", err)
			}
			return
		}
	}
	bot := feishu.NewHub(feishuRuntimeHooks(api))
	// 进度事件（工具、思考、正文）从 main 的 emit 进 api.bot。
	// 终端这条长连接如果不挂上去，卡片只有自己的秒表，整轮做完才换上答案。
	api.bot = bot
	bot.SetLog(cliFeishuRoomLog())
	bot.SetInbound(func(in feishu.Inbound) {
		h.write("feishu.inbound", clitui.FeishuLine{
			ChatID:   in.ChatID,
			ChatName: in.ChatName,
			ChatKind: in.ChatKind,
			From:     in.From,
			Text:     in.Text,
			At:       in.At,
		})
	})
	bot.Sync(cliFeishuBots(settings))
	h.feishu = bot
	log.Printf("feishu(cli): 已接上 %d 个机器人", len(cliFeishuBots(settings)))
	return func() {
		bot.Sync(nil)
		// 防抖窗口里可能还压着没落盘的消息，退出前写掉。
		bot.Flush()
		holder.Close()
	}
}

// cliFeishuBots 把配置里的机器人翻成长连接要的名单。
func cliFeishuBots(settings *config.Store) []feishu.Bot {
	if settings == nil {
		return nil
	}
	var out []feishu.Bot
	for _, b := range settings.Get().FeishuBots {
		cfg := feishuConfig(b)
		if cfg.AppID == "" || cfg.AppSecret == "" {
			continue
		}
		out = append(out, feishu.Bot{ID: b.ID, Config: cfg})
	}
	return out
}

// cliFeishuRoomLog 是终端读的 room log 路径，和桌面共用同一份。
func cliFeishuRoomLog() string {
	return filepath.Join(mustDataDir(), "feishu-rooms.json")
}
