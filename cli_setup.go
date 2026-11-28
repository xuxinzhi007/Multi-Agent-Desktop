package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/config"
	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/workdir"
)

var errApprovalNoTTY = errors.New("没有交互终端，审批已拒绝")

// cliSettings 是 CLI 首次配置模型时用来落盘的设置。桌面路径在 main 里注入。
var cliSettings *config.Store

func rejectBroadCLIDir(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	if workdir.TooBroad(dir) {
		return fmt.Errorf("%s\n请先进入一个项目目录再运行 npm run cli，例如：cd 你的仓库 && npm run cli", workdir.RejectReason)
	}
	return nil
}

func printResumeHint(h *headlessIO, agentID string) {
	if strings.TrimSpace(agentID) == "" {
		return
	}
	w := io.Writer(os.Stderr)
	if h != nil && h.errOut != nil {
		w = h.errOut
	}
	fmt.Fprintln(w, "接着上次会话：npm run cli -- -resume")
}

func ensureCLIModelConfigured(h *headlessIO, mgr *agent.Manager) error {
	if mgr == nil {
		return nil
	}
	if _, ok := pickBestCLIProvider(mgr.Providers()); ok {
		return nil
	}
	// 已经有厂商配置（含测试用的 mock）就不再进向导，缺的是连通性而不是「没配过」。
	if cfg := mgr.LLMConfig(); cfg.Provider != "" {
		return nil
	}
	if len(mgr.Providers()) > 0 {
		return nil
	}
	if h == nil || !h.inputIsTTY() {
		return errors.New("还没有配置模型。在终端运行 npm run cli，按提示填写厂商、API Key 和模型。")
	}
	return guideCLISetup(h, cliSettings, mgr)
}

func guideCLISetup(h *headlessIO, settings *config.Store, mgr *agent.Manager) error {
	out := io.Writer(os.Stderr)
	if h != nil && h.errOut != nil {
		out = h.errOut
	} else if h != nil && h.out != nil {
		out = h.out
	}
	fmt.Fprint(out, `还没有配置模型。在这里填一次即可，不用先去桌面端。

厂商（deepseek / openai / claude / ollama / llamacpp / qoder / doubao-cli）：`)
	provider, err := readSetupLine(h)
	if err != nil {
		return err
	}
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "doubao" {
		provider = llm.DoubaoCLIProvider
	}
	switch provider {
	case "deepseek", "openai", "claude", "ollama", "llamacpp", "qoder", llm.DoubaoCLIProvider:
	case "":
		return errors.New("没有填写厂商")
	default:
		return fmt.Errorf("还不支持这个厂商：%s", provider)
	}

	fmt.Fprint(out, "API Key（ollama / llamacpp / doubao-cli / 已登录的 qoder 可留空）：")
	key, err := readSetupLine(h)
	if err != nil {
		return err
	}
	key = strings.TrimSpace(key)

	fmt.Fprint(out, "模型名（可留空用默认）：")
	model, err := readSetupLine(h)
	if err != nil {
		return err
	}
	model = strings.TrimSpace(model)

	cfg := llm.Config{Provider: provider, APIKey: key, Model: model}
	if provider == "ollama" && cfg.BaseURL == "" {
		cfg.BaseURL = "http://127.0.0.1:11434"
	}
	if provider == "llamacpp" && cfg.BaseURL == "" {
		cfg.BaseURL = "http://127.0.0.1:8080"
	}
	cfg = providerDefaultModel(cfg)
	if !providerReadyForCLI(cfg) && provider != "ollama" && provider != "llamacpp" && provider != llm.DoubaoCLIProvider && provider != "qoder" {
		return errors.New("这个厂商需要 API Key 才能用")
	}
	if settings != nil {
		saved, err := settings.UpsertProvider(cfg)
		if err != nil {
			return fmt.Errorf("保存模型配置失败：%w", err)
		}
		if mgr != nil {
			mgr.SetProviders(saved)
			mgr.SetLLMConfig(cfg)
		}
	} else if mgr != nil {
		mgr.SetProviders(append(mgr.Providers(), cfg))
		mgr.SetLLMConfig(cfg)
	}
	fmt.Fprintf(out, "已保存 %s/%s。现在可以直接交代任务。\n", cfg.Provider, cfg.Model)
	return nil
}

func readSetupLine(h *headlessIO) (string, error) {
	if h != nil {
		return h.readLine()
	}
	r := bufio.NewReader(os.Stdin)
	s, err := r.ReadString('\n')
	if len(s) == 0 && err != nil {
		return "", err
	}
	return strings.TrimRight(s, "\r\n"), nil
}
