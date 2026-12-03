package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 验证仓库里真实存在的 .cursor/skills 下这几条技能能被发现、且 description 解析正常。
// 只读真实文件，不造临时目录——造临时目录测不出「我放的位置对不对」。
func TestRepoWorkflowSkillsDiscovered(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// internal/skill -> 仓库根
	repoRoot := filepath.Clean(filepath.Join(wd, "..", ".."))
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Skipf("找不到仓库根：%v", err)
	}

	list := DiscoverSkills(repoRoot, nil, nil)
	byName := map[string]Skill{}
	for _, sk := range list {
		byName[sk.Name] = sk
	}

	want := []string{
		"dev-workflow",      // 阶段流程总入口
		"scenario-matrix",   // 多场景验收清单
		"prd-reverse",       // 从代码反推需求
		"business-analysis", // 业务与文档分析
		"code-review",       // 评审顺序与输出格式
	}
	for _, name := range want {
		sk, ok := byName[name]
		if !ok {
			var got []string
			for n := range byName {
				got = append(got, n)
			}
			t.Fatalf("没发现技能 %q；当前发现到：%v", name, got)
		}
		if strings.TrimSpace(sk.Description) == "" {
			t.Fatalf("%q 的 description 为空，模型不会知道何时用它", name)
		}
		if sk.Body != "" {
			t.Fatalf("%q 发现阶段就带了正文，违反懒加载", name)
		}
		if !strings.Contains(sk.Description, "时用它") &&
			!strings.Contains(sk.Description, "就用它") {
			t.Fatalf("%q 的 description 没写触发条件：%q", name, sk.Description)
		}
		t.Logf("%s: %d 字节描述 | %s", name, len(sk.Description), truncDesc(sk.Description, 80))

		// 全文必须能读出来，且确实是 Markdown 正文。
		full, ok := ReadDiscoveredSkill(name, repoRoot, nil, nil)
		if !ok {
			t.Fatalf("%q 列表里有，但读全文失败", name)
		}
		if len(full.Body) < 500 {
			t.Fatalf("%q 正文只有 %d 字节，像是没写内容", name, len(full.Body))
		}
		if !strings.Contains(full.Body, "## ") {
			t.Fatalf("%q 正文没有二级标题，结构不对", name)
		}
	}
}

func truncDesc(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
