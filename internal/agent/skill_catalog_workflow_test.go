package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 验证真实注入链路（skillCatalogFor，不是 DiscoverSkills）能不能看到仓库里
// .cursor/skills 下这批工作流技能。系统提示里的清单就是由它生成的。
func TestSkillCatalogSeesRepoWorkflowSkills(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Clean(filepath.Join(wd, "..", ".."))
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Skipf("找不到仓库根：%v", err)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MAD_SKILL_DIRS", "")

	m := newTestManager(t)

	cat := m.skillCatalogFor(repoRoot)
	if strings.TrimSpace(cat) == "" {
		t.Fatalf("清单为空，仓库里的技能一个都没注入")
	}
	for _, name := range []string{"dev-workflow", "scenario-matrix", "prd-reverse", "business-analysis"} {
		if !strings.Contains(cat, name) {
			t.Fatalf("注入清单里没有 %q；实际清单：\n%s", name, cat)
		}
	}

	// 清单要轻：只带名字和截断后的描述，不能把正文塞进来。
	full, _ := os.ReadFile(filepath.Join(repoRoot, ".cursor", "skills", "dev-workflow", "SKILL.md"))
	bodyMarker := "## feature：从需求到可验收"
	if strings.Contains(cat, bodyMarker) {
		t.Fatalf("清单里混进了正文（%q），违反懒加载", bodyMarker)
	}
	t.Logf("清单 %d 字节，源文件 %d 字节，比例 %.1f%%",
		len(cat), len(full), float64(len(cat))*100/float64(len(full)))
	t.Logf("实际清单：\n%s", cat)
}

// 新建技能目录后，指纹必须变、缓存必须失效，否则用户新增技能要重启才生效。
func TestSkillCatalogInvalidatesOnNewSkillDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MAD_SKILL_DIRS", "")

	m := newTestManager(t)
	ws := t.TempDir()

	before := m.skillCatalogFor(ws)
	if strings.Contains(before, "later-added") {
		t.Fatalf("前置不成立：还没建就已经出现")
	}

	writeSkillMD(t, filepath.Join(ws, ".cursor", "skills"), "later-added", "后加的技能", "body")

	after := m.skillCatalogFor(ws)
	if !strings.Contains(after, "later-added") {
		t.Fatalf("新增技能目录后清单没刷新（缓存未失效）；清单=%q", after)
	}
}
