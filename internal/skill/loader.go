package skill

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ReadSkill 安全加载技能内容（永不崩溃）
func ReadSkill(name string) (string, error) {
	// 过滤非法字符：只允许字母/数字/连字符/下划线
	name = regexp.MustCompile(`[^a-zA-Z0-9_-]`).ReplaceAllString(name, "_")
	// 1. 用户级技能 (~/.mad/skill/)
	userPath := filepath.Join(os.Getenv("HOME"), ".mad", "skill", name+".md")
	if content, ok := loadFile(userPath); ok {
		return content, nil
	}

	// 2. 项目级技能 (./skill/)
	projectPath := filepath.Join("skill", name+".md")
	if content, ok := loadFile(projectPath); ok {
		return content, nil
	}

	// 3. 系统级技能 (内置兜底)
	if content, ok := loadBuiltin(name); ok {
		return content, nil
	}

	// 4. 安全降级：返回创建指引
	return "⚠️ 技能 '" + name + "' 未找到\n\n" +
		"请通过以下方式添加：\n" +
		"- 项目级：创建 ./skill/" + name + ".md\n" +
		"- 个人级：mad save-skill --name " + name + " --body '...'", nil
}

// loadFile 安全加载文件（路径校验+脱敏）
func loadFile(path string) (string, bool) {

	content, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}

	// 敏感信息脱敏
	return sanitize(string(content)), true
}

// loadBuiltin 加载系统内置技能
func loadBuiltin(name string) (string, bool) {
	switch name {
	case "business-analysis":
		return "# business-analysis\n\n用户说「分析业务」「理解业务」「这份文档什么意思」「影响哪些地方」「改这个会影响谁」「这个需求合理吗」时用它。把一份文档或一个需求拆成角色、流程、数据、规则、影响面，找出真问题和没写出来的约束。", true
	case "code-review":
		return "# code-review\n\n用户说「review 一下」「这版改动行不行」「帮我看看有没有问题」「能不能合」时用它。按固定顺序审改动：先看意图能不能说清，再看事实错误，最后才看风格；输出必须分「必须改 / 建议改 / 通过」，并给出可核查的依据。", true
	case "dev-workflow":
		return "# dev-workflow\n\n用户说做功能、修 bug、紧急修复、排查为什么、重构、整理流程、评审改动时用它。按 feature / test / fix / hotfix / debug / 重构 定阶段，每阶段有进入条件、必做动作和出口门禁。", true
	case "prd-reverse":
		return "# prd-reverse\n\n用户说「反推 PRD」「这代码到底在做什么」「从实现补文档」「需求是哪来的」「before 是什么」时用它。从现有代码/行为倒推需求文档：目标、用户、边界、隐含假设、缺失的需求项，并标出每条的置信度。", true
	case "scenario-matrix":
		return "# scenario-matrix\n\n用户说「只开发完成不等于没问题」「考虑多个场景」「是不是漏了什么情况」「为什么上线才发现」，或你要宣布做完了、写测试、评审改动时用它。一张清单逼你想清楚还有哪些情况没试过，按输入边界/状态/并发/失败/规模/可见性分类验证。", true
	case "window-memory":
		return "# window-memory\n\n降低 multi-agent-desktop 长时间使用的内存。悬浮岛已经去掉，不要再加第二块 WebView。在用户说内存、变卡、悬浮岛、迷你窗、WebView、WebContent、和主窗口联动、子进程时使用。", true
	case "parallel-triage":
		return "# parallel-triage\n\n排查 bug / 改代码前的调研阶段如何并行提速：并发只读工具、delegate 切块、矛盾测试用 git log -S 裁定时间线。凡是要读多个文件或多路追溯时先看这个。", true
	}
	return "", false
}

// sanitize 敏感信息脱敏
func sanitize(content string) string {
	return strings.ReplaceAll(content, os.Getenv("GITLAB_TOKEN"), "[REDACTED]")
}