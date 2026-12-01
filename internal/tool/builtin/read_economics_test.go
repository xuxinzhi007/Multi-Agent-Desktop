package builtin

// read_economics_test.go 验证读取/还原的上下文经济：
// 默认上限防止整文件灌进上下文；restore 一次拿回一次读取的量。
// 这两处是长任务被折叠/压缩拖慢的根因修复。

import (
	"fmt"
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
	if res.Status != tool.StatusOK {
		t.Fatalf("read failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, "line 2000") {
		t.Fatal("应包含第 2000 行")
	}
	if strings.Contains(res.Content, "line 2001") {
		t.Fatal("默认不应返回第 2001 行（上限 2000）")
	}
	if !strings.Contains(res.Content, "1000 more lines") {
		t.Fatalf("应提示还有 1000 行：%s", res.Content[len(res.Content)-80:])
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
	if strings.Contains(res.Content, "more lines") {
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
	if res.Status != tool.StatusOK {
		t.Fatalf("restore failed: %s", res.Content)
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