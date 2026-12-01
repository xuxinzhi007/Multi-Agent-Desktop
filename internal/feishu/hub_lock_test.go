package feishu

import (
	"path/filepath"
	"strings"
	"testing"
)

// 第一个进程拿到锁，第二个拿不到——否则两个进程会同时回同一条群消息。
func TestAcquireHubIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.lock")
	first, err := AcquireHub(path)
	if err != nil {
		t.Fatalf("第一个进程应当拿到锁：%v", err)
	}
	defer first.Close()

	second, err := AcquireHub(path)
	if err == nil {
		second.Close()
		t.Fatal("第二个进程不该拿到锁")
	}
	if !strings.Contains(err.Error(), "占用") {
		t.Fatalf("错误里要说明被占用：%v", err)
	}
}

// 释放之后别人才能接。
func TestAcquireHubAfterRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.lock")
	first, err := AcquireHub(path)
	if err != nil {
		t.Fatal(err)
	}
	first.Close()

	second, err := AcquireHub(path)
	if err != nil {
		t.Fatalf("释放后应当能拿到：%v", err)
	}
	second.Close()
}
