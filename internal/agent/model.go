package agent

// model.go 是已保存厂商、全局默认和会话级模型绑定。

import (
	"fmt"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/loop"
)

func llmReject(cfg llm.Config) error {
	if reason, ok := llm.DroppedProvider(cfg.Provider); ok {
		return fmt.Errorf("%s", reason)
	}
	if cfg.Provider == "" || cfg.Model == "" {
		return fmt.Errorf("这个会话还没有模型")
	}
	return nil
}

// SetTestModel 换成测试用的模型。产品路径不调用。
func (m *Manager) SetTestModel(model loop.Model) {
	if m == nil {
		return
	}
	m.testModel = model
}

func (m *Manager) SetLLMConfig(cfg llm.Config) {
	m.mu.Lock()
	m.llmCfg = cfg
	m.mu.Unlock()
}

func (m *Manager) SetProviders(list []llm.Config) {
	m.mu.Lock()
	m.providers = append([]llm.Config(nil), list...)
	m.mu.Unlock()
}

// ApplyProviderCreds 把这个厂商刚保存的地址和 Key 写进已经选了它的会话。
// 否则会话里留着上一把 Key，换过之后对话仍用旧登录。
func (m *Manager) ApplyProviderCreds(provider, apiKey, baseURL string) {
	if provider == "" {
		return
	}
	m.mu.RLock()
	list := make([]*Agent, 0, len(m.agents))
	for _, a := range m.agents {
		list = append(list, a)
	}
	m.mu.RUnlock()
	changed := false
	for _, a := range list {
		a.mu.Lock()
		if a.LLMCfg != nil && a.LLMCfg.Provider == provider {
			if apiKey != "" && a.LLMCfg.APIKey != apiKey {
				a.LLMCfg.APIKey = apiKey
				changed = true
			}
			if baseURL != "" && a.LLMCfg.BaseURL != baseURL {
				a.LLMCfg.BaseURL = baseURL
				changed = true
			}
		}
		a.mu.Unlock()
	}
	if changed {
		m.goSave()
	}
}

func (m *Manager) Providers() []llm.Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]llm.Config(nil), m.providers...)
}

func (m *Manager) SavedProvider(id string) (llm.Config, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, p := range m.providers {
		if p.Provider == id {
			return p, true
		}
	}
	return llm.Config{}, false
}

func (m *Manager) LLMConfig() llm.Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.llmCfg
}

// DefaultModel 是新建会话和还没选模型的会话要用的那一档。
// 先用当前记下的，没有再用已保存连接里第一个带模型名的。密钥不放进这份结果。
func (m *Manager) DefaultModel() (llm.Config, bool) {
	if m == nil {
		return llm.Config{}, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.defaultModelLocked()
}

func (m *Manager) defaultModelLocked() (llm.Config, bool) {
	if cfg, ok := usableModel(m.llmCfg); ok {
		return cfg, true
	}
	for _, p := range m.providers {
		if cfg, ok := usableModel(p); ok {
			return cfg, true
		}
	}
	return llm.Config{}, false
}

func usableModel(cfg llm.Config) (llm.Config, bool) {
	if cfg.Provider == "" {
		return llm.Config{}, false
	}
	if _, dropped := llm.DroppedProvider(cfg.Provider); dropped {
		return llm.Config{}, false
	}
	hadModel := cfg.Model != ""
	cfg = llm.ApplyDefaults(cfg)
	if cfg.Model == "" {
		return llm.Config{}, false
	}
	if !hadModel && cfg.Provider != llm.DoubaoCLIProvider {
		return llm.Config{}, false
	}
	cfg.APIKey = ""
	return cfg, true
}

// LLMConfigFor 返回这个会话自己的模型。没有该会话，或它还没选模型，就返回空配置。
func (m *Manager) LLMConfigFor(id string) llm.Config {
	a, ok := m.Get(id)
	if !ok {
		return llm.Config{}
	}
	return a.EffectiveLLM(m)
}

// SetAgentLLM 设置会话级模型配置（不影响其他会话）。
// TODO(secrets): LLMCfg 含 API Key，目前明文落在 sessions.db 的会话载荷里，后续迁移到 mygo.Secrets。
func (m *Manager) SetAgentLLM(id string, cfg llm.Config) error {
	a, ok := m.Get(id)
	if !ok {
		return fmt.Errorf("agent %s not found", id)
	}
	a.mu.Lock()
	// 零值配置表示这个会话还没选模型。用 nil，避免留下一份空配置。
	if cfg.Provider == "" {
		a.LLMCfg = nil
	} else {
		if cfg.APIKey == "" && a.LLMCfg != nil && a.LLMCfg.Provider == cfg.Provider {
			cfg.APIKey = a.LLMCfg.APIKey
		}
		cfg = fillSavedCreds(m, cfg)
		hadModel := cfg.Model != ""
		cfg = llm.ApplyDefaults(cfg)
		// 只有豆包 CLI 需要在存储时定死默认模型：executeDoubao 走 EffectiveLLM，不再补默认值。
		// 其余 provider 的默认模型留到真正建 client（llm.New / session_ops）时再回落，
		// 否则「选了 qoder 但没选具体模型」会被错误记成 DeepSeek-V4-Pro，丢掉「还没选模型」的语义。
		if !hadModel && cfg.Provider != llm.DoubaoCLIProvider {
			cfg.Model = ""
		}
		a.LLMCfg = &cfg
	}
	// 选了豆包 CLI 就走 CLI 后端：这条通道的工具循环在 CLI 进程里，
	// 不能再按 loop 去拼我们自己的工具注册表。换回别的模型时还原 loop。
	switch {
	case cfg.Provider == llm.DoubaoCLIProvider:
		a.Backend = "doubao"
	case a.Backend == "doubao":
		a.Backend = "loop"
	}
	a.mu.Unlock()
	m.goSave()
	return nil
}

// EffectiveLLM 只使用这个会话自己选的模型。
// 地址和 Key 从该厂商已保存的连接里补，不从另一份「当前模型」里拿名字。
func (a *Agent) EffectiveLLM(m *Manager) llm.Config {
	a.mu.Lock()
	cfg := a.LLMCfg
	a.mu.Unlock()
	if cfg == nil || cfg.Provider == "" {
		return llm.Config{}
	}
	out := *cfg
	saved := fillSavedCreds(m, out)
	if saved.BaseURL != "" {
		out.BaseURL = saved.BaseURL
	}
	if saved.APIKey != "" {
		out.APIKey = saved.APIKey
	}
	base := m.LLMConfig()
	if out.Provider == base.Provider {
		if out.BaseURL == "" {
			out.BaseURL = base.BaseURL
		}
		if out.APIKey == "" {
			out.APIKey = base.APIKey
		}
	}
	return out
}

func fillSavedCreds(m *Manager, cfg llm.Config) llm.Config {
	saved, ok := m.SavedProvider(cfg.Provider)
	if !ok {
		return cfg
	}
	if saved.BaseURL != "" {
		cfg.BaseURL = saved.BaseURL
	}
	if saved.APIKey != "" {
		cfg.APIKey = saved.APIKey
	}
	return cfg
}
