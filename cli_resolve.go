package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/config"
	"multi-agent-desktop/internal/llm"
)

// cliView 是开场、状态栏和 banner 共用的只读快照。
// 解析已保存模型或 -m，但不因此创建会话。
type cliView struct {
	Cwd          string
	AgentID      string
	WantModel    string
	Model        llm.Config
	HasModel     bool
	ModelLabel   string
	ApprovalMode string
	ExtraDirs    int
	OpeningLine  string
}

// resolveCLIView 是开场文案、状态栏、banner、-m 和第一条消息建会话前
// 共用的模型/目录解析入口。TUI 只渲染这份数据。
func resolveCLIView(mgr *agent.Manager, agentID, cwd, wantModel string) cliView {
	view := cliView{
		Cwd:        cwd,
		AgentID:    agentID,
		WantModel:  strings.TrimSpace(wantModel),
		ModelLabel: "未选模型",
	}
	if cfg, ok := resolveCLIModelPref(mgr, agentID, view.WantModel); ok {
		view.Model = cfg
		view.HasModel = true
		view.ModelLabel = formatCLIModelLabel(cfg)
	}
	if mgr != nil && agentID != "" {
		if a, ok := mgr.Get(agentID); ok {
			view.ExtraDirs = len(a.EffectiveExtraDirs())
		}
		if mgr.Approvals() != nil {
			view.ApprovalMode = string(mgr.Approvals().ModeOf(agentID))
		}
	} else if mgr != nil {
		view.ApprovalMode = mgr.PreferredPermission()
	}
	view.OpeningLine = cliOpeningText(cwd, view.ModelLabel, view.HasModel)
	return view
}

func resolveCLIModelPref(mgr *agent.Manager, agentID, want string) (llm.Config, bool) {
	want = strings.TrimSpace(want)
	if want != "" {
		if cfg, err := lookupCLIModel(mgr, want); err == nil {
			return cfg, true
		}
	}
	return resolvedCLIModel(mgr, agentID)
}

func cliOpeningText(cwd, label string, hasModel bool) string {
	dir := shortPath(cwd)
	if hasModel {
		return "当前目录 " + dir + "，模型 " + label + "。直接交代任务即可。"
	}
	return "当前目录 " + dir + "。直接交代任务即可。"
}

func cliOpeningLine(mgr *agent.Manager, cwd string) string {
	return resolveCLIView(mgr, "", cwd, "").OpeningLine
}

func ensureAgentModelReady(mgr *agent.Manager, a *agent.Agent) {
	if mgr == nil || a == nil {
		return
	}
	rawCur := a.EffectiveLLM(mgr)
	if rawCur.Provider != "" && rawCur.Model != "" && rawCur.Provider != "mock" {
		cur := llm.ApplyDefaults(rawCur)
		if cur.Model != rawCur.Model {
			_ = mgr.SetAgentLLM(a.ID, cur)
		}
		return
	}
	remembered := mgr.LLMConfig()
	if remembered.Provider != "" && remembered.Model != "" && remembered.Provider != "mock" {
		_ = mgr.SetAgentLLM(a.ID, remembered)
		return
	}
	if best, ok := pickBestCLIProvider(mgr.Providers()); ok {
		_ = mgr.SetAgentLLM(a.ID, best)
	}
}

// sameCLIWorkDir 判断两个目录是不是同一个项目路径。
func sameCLIWorkDir(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	if ev, err := filepath.EvalSymlinks(absA); err == nil {
		absA = ev
	}
	if ev, err := filepath.EvalSymlinks(absB); err == nil {
		absB = ev
	}
	absA, absB = filepath.Clean(absA), filepath.Clean(absB)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(absA, absB)
	}
	return absA == absB
}

// sessionActivity 用最后一条消息时间（没有则用创建时间）判断谁更新。
func sessionActivity(a *agent.Agent) int64 {
	if a == nil {
		return 0
	}
	sn := a.Snapshot()
	best := sn.CreatedAt
	for _, msg := range sn.Messages {
		if msg.Timestamp > best {
			best = msg.Timestamp
		}
	}
	return best
}

func cliSessionsInDir(mgr *agent.Manager, cwd string) []*agent.Agent {
	if mgr == nil {
		return nil
	}
	var out []*agent.Agent
	for _, cand := range mgr.List() {
		if cand.Snapshot().ParentID != "" {
			continue
		}
		if !sameCLIWorkDir(cand.EffectiveWorkDir(mgr), cwd) {
			continue
		}
		out = append(out, cand)
	}
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			aj, ai := sessionActivity(out[j]), sessionActivity(out[i])
			nj, ni := len(out[j].Snapshot().Messages), len(out[i].Snapshot().Messages)
			if aj > ai || (aj == ai && nj > ni) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func latestCLISessionInDir(mgr *agent.Manager, cwd string) *agent.Agent {
	list := cliSessionsInDir(mgr, cwd)
	if len(list) == 0 {
		return nil
	}
	return list[0]
}

// ensureCLIAgent 保证 CLI 有一个能跑的会话。
//
// 默认**新建**一个（目录就是 cwd），而不是抓 list[0]——CLI 最怕一启动就接进
// 昨天的上下文。要接旧的显式用 -agent/-resume。
func ensureCLIAgent(mgr *agent.Manager, id, cwd string, resume bool) (string, error) {
	if mgr == nil {
		return "", errors.New("没有会话内核")
	}
	if id != "" {
		a, ok := mgr.Get(id)
		if !ok {
			return "", fmt.Errorf("没有这个会话：%s", id)
		}
		if cur := a.EffectiveWorkDir(mgr); !validDir(cur) && cwd != "" {
			if err := mgr.SetAgentWorkDir(id, cwd); err != nil {
				return "", err
			}
		}
		ensureAgentModelReady(mgr, a)
		return id, nil
	}
	if resume {
		picked := latestCLISessionInDir(mgr, cwd)
		if picked == nil {
			return "", errors.New("这个目录还没有会话可接")
		}
		id = picked.ID
		if cur := picked.EffectiveWorkDir(mgr); !validDir(cur) && cwd != "" {
			if err := mgr.SetAgentWorkDir(id, cwd); err != nil {
				return "", err
			}
		}
		ensureAgentModelReady(mgr, picked)
		return id, nil
	}

	leadName := "Main"
	if cwd != "" {
		if base := filepath.Base(cwd); base != "" && base != "." && base != string(filepath.Separator) {
			leadName = base
		}
	}
	a := mgr.CreateInheriting(leadName, "主对话", "")
	ensureAgentModelReady(mgr, a)
	if cwd != "" {
		if err := mgr.SetAgentWorkDir(a.ID, cwd); err != nil {
			return "", err
		}
	}
	return a.ID, nil
}

// startCLISession 在第一条消息或 /new 时建会话，并把 -m / 已记下的模型绑上去。
// 与开场 resolveCLIView 走同一套模型解析。
func startCLISession(mgr *agent.Manager, id, cwd string, resume bool, wantModel string) (string, error) {
	id, err := ensureCLIAgent(mgr, id, cwd, resume)
	if err != nil {
		return "", err
	}
	if err := applyCLIModel(mgr, id, wantModel); err != nil {
		return id, err
	}
	return id, nil
}

func providerDefaultModel(p llm.Config) llm.Config {
	p = llm.ApplyDefaults(p)
	if p.Model != "" {
		return p
	}
	switch p.Provider {
	case "deepseek":
		p.Model = "deepseek-chat"
	case "openai":
		p.Model = "gpt-4o"
	case "claude":
		p.Model = "claude-sonnet-4-5"
	}
	return p
}

func providerReadyForCLI(p llm.Config) bool {
	p = providerDefaultModel(p)
	if p.Provider == "" || p.Provider == "mock" || p.Model == "" {
		return false
	}
	if p.Provider == llm.DoubaoCLIProvider {
		return true
	}
	if p.Provider == "qoder" && p.APIKey == "" {
		if saved, ok := llm.LocalQoder(); ok && saved.APIKey != "" {
			return true
		}
	}
	return p.APIKey != ""
}

func withoutRemovedLocalProviders(current llm.Config, providers []llm.Config) (llm.Config, []llm.Config) {
	filtered := make([]llm.Config, 0, len(providers))
	for _, p := range providers {
		if !llm.IsRemovedLocalProvider(p.Provider) {
			filtered = append(filtered, p)
		}
	}
	if llm.IsRemovedLocalProvider(current.Provider) {
		current = llm.Config{}
		if best, ok := pickBestCLIProvider(filtered); ok {
			current = best
		}
	}
	return current, filtered
}

func migrateRemovedLocalSessions(mgr *agent.Manager) {
	if mgr == nil {
		return
	}
	best, hasBest := pickBestCLIProvider(mgr.Providers())
	for _, a := range mgr.List() {
		cfg := a.Snapshot().LLMCfg
		if cfg == nil || !llm.IsRemovedLocalProvider(cfg.Provider) {
			continue
		}
		next := llm.Config{}
		if hasBest {
			next = best
		}
		_ = mgr.SetAgentLLM(a.ID, next)
	}
}

func pickBestCLIProvider(providers []llm.Config) (llm.Config, bool) {
	// 优先选择带默认/明确模型且连通就绪的 Provider（qoder 默认排在空模型云端之前）
	for _, p := range providers {
		cand := llm.ApplyDefaults(p)
		if cand.Model != "" && providerReadyForCLI(cand) {
			return cand, true
		}
	}
	for _, p := range providers {
		cand := providerDefaultModel(p)
		if providerReadyForCLI(cand) {
			return cand, true
		}
	}
	return llm.Config{}, false
}

// resolvedCLIModel 给出开场和状态栏该用的模型。
// 已经有会话时只看这个会话自己的模型，没有就显示未选，不用另一份默认模型顶上。
// 还没有会话时，才用已保存厂商里就绪的默认项。不因此创建会话。
func resolvedCLIModel(mgr *agent.Manager, agentID string) (llm.Config, bool) {
	if mgr == nil {
		return llm.Config{}, false
	}
	if agentID != "" {
		if _, exists := mgr.Get(agentID); exists {
			return displayableCLIModel(mgr.LLMConfigFor(agentID))
		}
	}
	remembered := mgr.LLMConfig()
	if remembered.Provider != "" && remembered.Model != "" && remembered.Provider != "mock" {
		if cfg, ok := displayableCLIModel(remembered); ok {
			return cfg, true
		}
	}
	if best, ok := pickBestCLIProvider(mgr.Providers()); ok {
		return best, true
	}
	for _, p := range mgr.Providers() {
		if cfg, ok := displayableCLIModel(p); ok {
			return cfg, true
		}
	}
	return llm.Config{}, false
}

// displayableCLIModel 判断一份配置能不能作为「已选模型」展示。
// mock 和空厂商不算；模型名可按厂商默认值补上。不要求此刻网络可达。
func displayableCLIModel(raw llm.Config) (llm.Config, bool) {
	cfg := providerDefaultModel(raw)
	if cfg.Provider == "" || cfg.Provider == "mock" {
		return llm.Config{}, false
	}
	if cfg.Model == "" && cfg.Provider != llm.DoubaoCLIProvider {
		return llm.Config{}, false
	}
	return cfg, true
}

func formatCLIModelLabel(cfg llm.Config) string {
	if cfg.Provider == "" {
		return "未选模型"
	}
	if cfg.Model != "" {
		return cfg.Provider + "/" + shortModel(cfg.Model)
	}
	return cfg.Provider
}

func resolvedCLIModelLabel(mgr *agent.Manager, agentID string) (string, bool) {
	cfg, ok := resolvedCLIModel(mgr, agentID)
	if !ok {
		return "未选模型", false
	}
	return formatCLIModelLabel(cfg), true
}

func validDir(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// lookupCLIModel 把 -m / /model 的写法解析成一份已保存厂商配置，不要求已有会话。
func lookupCLIModel(mgr *agent.Manager, want string) (llm.Config, error) {
	want = strings.TrimSpace(want)
	if want == "" {
		return llm.Config{}, errors.New("没有填写模型")
	}
	if mgr == nil {
		return llm.Config{}, errors.New("没有会话内核")
	}
	list := mgr.Providers()
	// 支持直接传 provider/model（例如 qoder/Ultimate 或 deepseek/deepseek-reasoner）
	if slash := strings.IndexByte(want, '/'); slash > 0 {
		prov := strings.TrimSpace(want[:slash])
		mod := strings.TrimSpace(want[slash+1:])
		if prov != "" && mod != "" {
			for _, c := range list {
				if c.Provider == prov {
					cfg := llm.ApplyDefaults(c)
					cfg.Model = mod
					return cfg, nil
				}
			}
		}
	}

	labels := make([]string, 0, len(list))
	for i, c := range list {
		c = providerDefaultModel(c)
		label := c.Provider
		if c.Model != "" {
			label = c.Provider + "/" + c.Model
		}
		labels = append(labels, fmt.Sprintf("%d:%s", i+1, label))
	}
	for i, c := range list {
		rawLabel := c.Provider
		if c.Model != "" {
			rawLabel = c.Provider + "/" + c.Model
		}
		filled := providerDefaultModel(c)
		filledLabel := filled.Provider
		if filled.Model != "" {
			filledLabel = filled.Provider + "/" + filled.Model
		}
		if want == fmt.Sprint(i+1) || want == c.Provider || want == c.Model || want == rawLabel || want == filledLabel {
			if filled.Model == "" && filled.Provider != llm.DoubaoCLIProvider {
				return llm.Config{}, fmt.Errorf("%s 这条连接没有填模型，先补一个（-m %s/<模型>）", c.Provider, c.Provider)
			}
			return filled, nil
		}
	}
	if len(labels) == 0 {
		return llm.Config{}, fmt.Errorf("没有这个模型：%s（还没保存过任何模型，请在终端按提示配置，或先运行 npm run cli 完成首次设置）", want)
	}
	return llm.Config{}, fmt.Errorf("没有这个模型：%s（已保存：%s）", want, strings.Join(labels, "、"))
}

// applyCLIModel 把 -m 的写法落到会话上。语义与 TUI 的 /model 一致，
// 免得两个入口各认一套写法。
func applyCLIModel(mgr *agent.Manager, id, want string) error {
	want = strings.TrimSpace(want)
	if want == "" || mgr == nil || id == "" {
		return nil
	}
	cfg, err := lookupCLIModel(mgr, want)
	if err != nil {
		return err
	}
	if err := mgr.SetAgentLLM(id, cfg); err != nil {
		return err
	}
	rememberUserModel(mgr, mgr.LLMConfigFor(id))
	return nil
}

// applyCLIPermission 把 CLI 传入的审批档（--permission）落到刚建好的会话上。
// 空串不动作。不认识的名字直接报错，不收成别的档。
func applyCLIPermission(mgr *agent.Manager, id, want string) error {
	want = strings.TrimSpace(want)
	if want == "" || mgr == nil || id == "" {
		return nil
	}
	switch strings.ToLower(want) {
	case "ask", "auto", "readonly", "full", "plan":
	default:
		return fmt.Errorf("未知权限档 %q（可选：ask / auto / full / readonly / plan）", want)
	}
	m := approval.ParseMode(want)
	mgr.SetPermissionMode(id, string(m))
	rememberUserPermission(string(m))
	return nil
}

// rememberUserModel 把这次选中的模型记成下次新建会话的默认。
// 不把密钥再抄一份：地址和 Key 仍从已保存的厂商连接里补。
func rememberUserModel(mgr *agent.Manager, cfg llm.Config) {
	if mgr == nil || cfg.Provider == "" || cfg.Provider == "mock" || cfg.Model == "" {
		return
	}
	kept := llm.Config{Provider: cfg.Provider, Model: cfg.Model, Thinking: cfg.Thinking, BaseURL: cfg.BaseURL}
	mgr.SetLLMConfig(kept)
	if cliSettings != nil {
		_ = cliSettings.SetLLM(kept)
	}
}

// rememberUserPermission 把这次选中的审批档记成下次新建会话的默认。
func rememberUserPermission(mode string) {
	mode = strings.TrimSpace(mode)
	if mode == "" || cliSettings == nil {
		return
	}
	_ = cliSettings.SetPermissionMode(mode)
}

// seedRememberedChoices 在全局还没记下模型和审批档时，分别用最近一次真正写过该字段的根会话补上。
// 一条会话只有模型、审批档是空的，不能挡住另一条会话上已经选好的档。
func seedRememberedChoices(settings *config.Store, mgr *agent.Manager) {
	if settings == nil || mgr == nil {
		return
	}
	st := settings.Get()
	if st.LLM.Provider == "" || st.LLM.Model == "" {
		if cfg, ok := latestRememberedModel(mgr); ok {
			mgr.SetLLMConfig(cfg)
			_ = settings.SetLLM(cfg)
		}
	}
	if strings.TrimSpace(st.PermissionMode) == "" {
		if mode := latestRememberedMode(mgr); mode != "" {
			_ = settings.SetPermissionMode(mode)
			st.PermissionMode = mode
		}
	}
	if strings.TrimSpace(st.PermissionMode) != "" {
		mgr.SetPreferredPermission(st.PermissionMode)
	}
}

func latestRememberedModel(mgr *agent.Manager) (llm.Config, bool) {
	var best llm.Config
	var bestAt int64
	found := false
	for _, a := range mgr.List() {
		sn := a.Snapshot()
		if sn.ParentID != "" || sn.LLMCfg == nil {
			continue
		}
		cfg := sn.LLMCfg
		if cfg.Provider == "" || cfg.Model == "" || cfg.Provider == "mock" {
			continue
		}
		at := sessionActivity(a)
		if found && at < bestAt {
			continue
		}
		best = llm.Config{Provider: cfg.Provider, Model: cfg.Model, Thinking: cfg.Thinking, BaseURL: cfg.BaseURL}
		bestAt = at
		found = true
	}
	return best, found
}

func latestRememberedMode(mgr *agent.Manager) string {
	var mode string
	var bestAt int64
	found := false
	for _, a := range mgr.List() {
		sn := a.Snapshot()
		if sn.ParentID != "" {
			continue
		}
		cur := strings.TrimSpace(sn.PermissionMode)
		if cur == "" {
			continue
		}
		at := sessionActivity(a)
		if found && at < bestAt {
			continue
		}
		mode = cur
		bestAt = at
		found = true
	}
	return mode
}
