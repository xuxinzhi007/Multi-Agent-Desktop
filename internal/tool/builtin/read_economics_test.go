package builtin

// read_economics_test.go 验证读取/还原的上下文经济：
// 默认上限防止整文件灌进上下文；restore 一次拿回一次读取的量。
// 这两处是长任务被折叠/压缩拖慢的根因修复。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"multi-agent-desktop/internal/tool"
)

// 大文件默认读取被截到 2000 行，并给出续读提示。
func TestReadFileDefaultCap(t *testing.T) {
	dir := tmpDir(t)
	var b strings.Builder
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	writeFile(t, dir, "big.txt", b.String())

	r := &ReadFile{WorkDir: dir}
	res := invoke(t, r, `{"path":"big.txt"}`)
	if res.Status != tool.StatusTruncated {
		t.Fatalf("文件还有剩余，应为 truncated：%s", res.Status)
	}
	if !strings.Contains(res.Content, "line 2000") {
		t.Fatal("应包含第 2000 行")
	}
	if strings.Contains(res.Content, "line 2001") {
		t.Fatal("默认不应返回第 2001 行（上限 2000）")
	}
	if !strings.Contains(res.Content, "本文件共 3000 行") {
		t.Fatalf("应提示总行数与断点：%s", res.Content[len(res.Content)-80:])
	}
	if !strings.Contains(res.Content, "offset=2000") {
		t.Fatalf("应给出可用的续读参数：%s", res.Content[len(res.Content)-80:])
	}
}

// 显式 limit 优先于默认上限；offset 续读正常。
func TestReadFileExplicitLimitAndOffset(t *testing.T) {
	dir := tmpDir(t)
	var b strings.Builder
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	writeFile(t, dir, "big.txt", b.String())

	r := &ReadFile{WorkDir: dir}
	res := invoke(t, r, `{"path":"big.txt","offset":2000,"limit":500}`)
	if !strings.Contains(res.Content, "line 2001") || !strings.Contains(res.Content, "line 2500") {
		t.Fatal("offset/limit 应读到 2001-2500")
	}
	if strings.Contains(res.Content, "line 2501") {
		t.Fatal("limit=500 不该越过 2500")
	}
}

// 小文件不受默认上限影响。
func TestReadFileSmallFileUnchanged(t *testing.T) {
	dir := tmpDir(t)
	writeFile(t, dir, "small.txt", "alpha\nbeta\n")
	r := &ReadFile{WorkDir: dir}
	res := invoke(t, r, `{"path":"small.txt"}`)
	if !strings.Contains(res.Content, "alpha") || !strings.Contains(res.Content, "beta") {
		t.Fatalf("小文件应完整返回：%s", res.Content)
	}
	if strings.Contains(res.Content, "已截断") {
		t.Fatal("小文件不该有截断提示")
	}
}

// restore 默认一次返回 2000 行（与 read_file 默认对齐），不再 200 行挤牙膏。
func TestRestoreObservationDefaultReturnsFullRead(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	for i := 1; i <= 2500; i++ {
		fmt.Fprintf(&b, "obs line %d\n", i)
	}
	if _, err := tool.SaveObservation(dir, "call_x", []byte(b.String())); err != nil {
		t.Fatal(err)
	}
	r := &RestoreObservation{ObservDir: dir}
	res := invoke(t, r, `{"call_id":"call_x"}`)
	if res.Status != tool.StatusTruncated {
		t.Fatalf("还有剩余行，应为 truncated：%s", res.Status)
	}
	if !strings.Contains(res.Content, "obs line 2000") {
		t.Fatal("默认应一次返回到第 2000 行")
	}
	if strings.Contains(res.Content, "obs line 2001") {
		t.Fatal("默认上限 2000，不该返回 2001")
	}
	if !strings.Contains(res.Content, "500 行未显示") {
		t.Fatalf("应提示剩余 500 行：%s", res.Content[len(res.Content)-80:])
	}
}

// 一页装不下的文件：第一页是从第 1 行开始的连续原文，页脚的 offset 落在锚点之前，续读能看到锚点。
func TestReadPageContinuationReachesAnchor(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	for i := 0; i < 3000; i++ {
		if i == 1499 {
			sb.WriteString("func middleAnchor() string { return \"MIDDLE_MARKER_XYZ\" }\n")
			continue
		}
		fmt.Fprintf(&sb, "func filler%04d() int { return %d }\n", i, i)
	}
	if err := os.WriteFile(filepath.Join(dir, "big.go"), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := tool.NewRegistry()
	reg.Register(&ReadFile{WorkDir: dir})
	in, _ := json.Marshal(map[string]any{"path": "big.go"})
	res := reg.Invoke(context.Background(), tool.Call{ID: "callA", Name: "read_file", Input: in})
	if len(res.Content) > tool.ContentPageBytes {
		t.Fatalf("第一页 %d 字节，超过一页预算 %d", len(res.Content), tool.ContentPageBytes)
	}
	if strings.Contains(res.Content, "中间省略") || strings.Contains(res.Content, "不是连续原文") {
		t.Fatalf("文件页被切成了头尾：%s", res.Content[len(res.Content)-200:])
	}
	if strings.Contains(res.Content, "MIDDLE_MARKER_XYZ") {
		t.Fatal("锚点落在第一页里，这个样本没有大过一页")
	}
	idx := strings.Index(res.Content, "offset=")
	if idx < 0 {
		t.Fatalf("缺续读参数：%s", res.Content[len(res.Content)-160:])
	}
	var off int
	if _, err := fmt.Sscanf(res.Content[idx:], "offset=%d", &off); err != nil || off <= 0 || off > 1499 {
		t.Fatalf("offset=%d 没有落在锚点之前", off)
	}
	if !strings.Contains(res.Content, "     1\tfunc filler0000") {
		t.Fatal("第一页不是从第 1 行开始的连续原文")
	}

	nextIn, _ := json.Marshal(map[string]any{"path": "big.go", "offset": off, "limit": off})
	next := reg.Invoke(context.Background(), tool.Call{ID: "callB", Name: "read_file", Input: nextIn})
	if len(next.Content) > tool.ContentPageBytes {
		t.Fatalf("续读页 %d 字节，超过一页预算", len(next.Content))
	}
	if !strings.Contains(next.Content, "MIDDLE_MARKER_XYZ") {
		t.Fatalf("按页脚续读没看到锚点，offset=%d", off)
	}
}
