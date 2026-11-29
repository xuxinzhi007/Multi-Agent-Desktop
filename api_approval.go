package main

// 审批与审计：待批队列、决定、权限模式、审计读取。

import (
	"fmt"

	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/audit"
)

// ListApprovals 返回所有还在等用户决定的写操作。
func (s *API) ListApprovals() []ApprovalView {
	if s.mgr == nil {
		return nil
	}
	center := s.mgr.Approvals()
	if center == nil {
		return nil
	}
	list := center.Pending()
	out := make([]ApprovalView, 0, len(list))
	for _, v := range list {
		out = append(out, toApprovalView(v))
	}
	return out
}

// DecideApproval 是审批卡上的那一下。remember 表示本会话对这个工具以后放行。
// 「本会话允许」的落盘由审批中心按段交给 Manager.RememberTool，这里不再
// 用卡片上的拼接签名另记一份，避免复合命令重启后对不上。
func (s *API) DecideApproval(id string, allow, remember bool) error {
	if s.mgr == nil {
		return fmt.Errorf("会话还没准备好")
	}
	center := s.mgr.Approvals()
	if center == nil {
		return fmt.Errorf("当前没有审批队列")
	}
	return center.Decide(id, allow, remember, "")
}

// ApplyProjectApproval 允许本次，并写入「本项目总是允许」（project-allow.json）。
// 没有工作区根时，审批中心仍会放行这一次，但不会写入项目清单。
func (s *API) ApplyProjectApproval(id string) error {
	if s.mgr == nil {
		return fmt.Errorf("会话还没准备好")
	}
	center := s.mgr.Approvals()
	if center == nil {
		return fmt.Errorf("当前没有审批队列")
	}
	return center.ApplyProject(id, "")
}

// RecentAudit 返回最近的副作用操作记录（只读）。
func (s *API) RecentAudit(limit int) ([]audit.Entry, error) {
	if s.mgr == nil {
		return nil, nil
	}
	log := s.mgr.Audit()
	if log == nil {
		return nil, nil
	}
	return log.Recent(limit)
}

// AuditPath 告诉界面审计日志落在哪。
func (s *API) AuditPath() string {
	if s.mgr == nil {
		return ""
	}
	if log := s.mgr.Audit(); log != nil {
		return log.Path()
	}
	return ""
}

// AgentPermission 返回这个会话的权限模式：ask / auto / full / readonly / plan。
func (s *API) AgentPermission(agentID string) string {
	c := s.mgr.Approvals()
	if c == nil {
		return string(approval.ModeAuto)
	}
	return string(c.ModeOf(agentID))
}

// SetAgentPermission 改这个会话的权限模式。
//
//	ask      谨慎模式：每次写操作都问
//	auto     默认档：工作区根内的文件编辑自动放行；bash 与其他写操作仍走审批
//	full     全部放开：写文件和命令都不再询问（危险）；不是 auto
//	readonly 只读，写操作直接拒绝
//	plan     计划模式：可阅读并给出计划，写文件与会改环境的命令直接拒绝
//
// 工作目录是工具层的硬边界，任何一档都放不开它；
// shellguard 对危险命令的拦截也不受模式影响。
// 模式落在会话上（sessions.db），重启后还是你选的那一档。
// 之前只存在审批中心的内存 map 里，用户选了自动，下次打开又变回每次问。
func (s *API) SetAgentPermission(agentID, mode string) (string, error) {
	if _, ok := s.mgr.Get(agentID); !ok {
		return "", fmt.Errorf("会话不存在")
	}
	c := s.mgr.Approvals()
	if c == nil {
		return "", fmt.Errorf("这个部署没有装审批中心")
	}
	m := approval.ParseMode(mode)
	c.SetMode(agentID, m)
	s.mgr.SetPermissionMode(agentID, string(m))
	// 改档后还挂着的卡按新档位收口：只读/计划一律拒绝；自动只放行
	// 本来就符合自动档的文件编辑（工作区根内），bash 与越界写仍保留；
	// full 则把还在等的卡（含 bash）全部放行，不再询问。
	c.ResolvePendingForMode(agentID, m)
	return string(m), nil
}
