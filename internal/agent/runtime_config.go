package agent

import (
	"fmt"
	"strings"

	"multi-agent-desktop/internal/wire"
)

// ACPConfig 是外部 ACP Agent 的启动配置。Runtime == "acp" 时有效。
//
// 实际定义在 internal/wire：agent.config / agent.profile / agent.created
// 的负载要带着它一起发给前端，而 wire 不能反向导入本包（会成环）。
// 这里用别名，本包内 `ACPConfig{...}`、`*ACPConfig`、以及 Copy() 全部照旧可用。
type ACPConfig = wire.ACPConfig

// 运行时取值。空串和旧的 "loop" 都按 native 处理，老 agents.json 无需迁移。
const (
	RuntimeNative = "native"
	RuntimeACP    = "acp"
)

// CanonicalRuntime 是运行时的唯一判定。空串和旧的 loop 是 native。
// 不认识的值 known=false，不得当成 native 去跑。
func CanonicalRuntime(raw string) (kind string, known bool) {
	switch strings.TrimSpace(raw) {
	case "", RuntimeNative, "loop":
		return RuntimeNative, true
	case RuntimeACP:
		return RuntimeACP, true
	default:
		return "", false
	}
}

// DisplayRuntime 给界面和落盘。认识的收成 native 或 acp，不认识的保留原文。
func DisplayRuntime(raw string) string {
	if kind, known := CanonicalRuntime(raw); known {
		return kind
	}
	return strings.TrimSpace(raw)
}

// EffectiveRuntime 返回这个会话当前生效的运行时。不认识时返回空串。
func (a *Agent) EffectiveRuntime() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	kind, known := CanonicalRuntime(a.Runtime)
	if !known {
		return ""
	}
	return kind
}

// SetRuntime 设置会话运行时与 ACP 启动配置。
// 切回 native 时保留已有 ACP 配置（用户可能切回来）；acp 配置由调用方校验过命令非空。
func (m *Manager) SetRuntime(id, runtime string, acp *ACPConfig) error {
	a, ok := m.Get(id)
	if !ok {
		return fmt.Errorf("agent %s not found", id)
	}
	kind, known := CanonicalRuntime(runtime)
	if !known {
		return fmt.Errorf("运行时只能是 native 或 acp")
	}
	a.mu.Lock()
	a.Runtime = kind
	if acp != nil {
		cp := *acp
		cp.Args = cleanEnvList(cp.Args)
		cp.Env = cleanEnvList(cp.Env)
		a.ACP = &cp
	}
	a.mu.Unlock()
	m.goSave()
	return nil
}

// setRuntimeState 写运行期连接状态并广播一次 agent.config。
// 只在状态切换时调用，不在每个 delta 上重复发；errText 非空即失败原因。
func (a *Agent) setRuntimeState(m *Manager, state, errText string) {
	a.mu.Lock()
	a.runtimeState = state
	a.runtimeError = errText
	a.mu.Unlock()
	m.emit("agent.config", a.viewMap())
}

// RuntimeState / RuntimeError 是只读访问器，供主程序出视图使用。
func (a *Agent) RuntimeState() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runtimeState
}

func (a *Agent) RuntimeError() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runtimeError
}

// cleanEnvList 去掉空白项，避免把空参数/空环境变量带进子进程。
func cleanEnvList(list []string) []string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// Copy 已随 ACPConfig 定义搬到 internal/wire（别名带过来的方法），
// 这里不再重复定义：Go 不允许给非本地类型加方法。
