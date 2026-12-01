package main

import (
	"log"
	"path/filepath"

	"multi-agent-desktop/internal/clitui"
	"multi-agent-desktop/internal/config"
	"multi-agent-desktop/internal/feishu"
)

// startCLIFeishu 让终端也能收飞书消息。
//
// 这里只接「拉消息」这一半：消息照样落进 room log，TUI 出未读标记。
// 回复、审批卡、卡片更新都不挂——终端是只读视角，飞书那边不会因为
// 终端开了就多出一条回复，主会话也不会被占用。
//
// 只读靠的是「不提供写钩子」：Service 里 Reply/Run 为 nil 时不外发。
// 这比加一个「dry run」开关更硬——没有路径能发出去。
//
// 同一时刻只允许一个进程持有长连接（见 feishu.AcquireHub）：
// 已经开着的桌面优先，终端只提示不抢。
func startCLIFeishu(settings *config.Store, h *headlessIO) func() {
	noop := func() {}
	if h == nil || settings == nil {
		return noop
	}
	if !feishuConfigured(settings) {
		h.feishuOff = "还没配飞书应用。先在桌面端填 App ID / App Secret，或设置 FEISHU_APP_ID / FEISHU_APP_SECRET。"
		return noop
	}
	holder, err := feishu.AcquireHub(feishu.DefaultLockPath())
	if err != nil {
		h.feishuOff = err.Error() + "。飞书消息在那边看，终端这边不重复接。"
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
	bot := feishu.NewHub(cliFeishuHooks())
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
	log.Printf("feishu(cli): 已接上 %d 个机器人（只读）", len(cliFeishuBots(settings)))
	return func() {
		bot.Sync(nil)
		// 防抖窗口里可能还压着没落盘的消息，退出前写掉。
		bot.Flush()
		holder.Close()
	}
}

// cliFeishuHooks 决定终端这个进程能对飞书做什么。
//
// 不给 Run / Working / Actions / Decide：终端不回消息、不建卡片、不批审批。
// 给 Patch / Reply：只为了收尾。上一次进程被强杀时，飞书上会留一张
// 「还在处理」的卡片；没有写能力就永远收不掉，用户下次发消息看到的
// 还是那张卡在转圈的老卡片。
//
// 收尾能力因此被限制在「清理已经没人管的卡片」这一个用途上，
// 不构成「终端会替你回消息」。
func cliFeishuHooks() feishu.Hooks {
	return feishu.Hooks{
		Dial:  feishu.Dial,
		Patch: feishu.PatchCard,
		Reply: feishu.ReplyText,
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
