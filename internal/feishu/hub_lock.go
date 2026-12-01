package feishu

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Holder 保证同一时刻只有一个进程连着飞书。
//
// 桌面和 CLI 都会构造 Hub，两个进程同时接长连接会出现重复应答：
// 同一条群消息被回两遍，卡片互相覆盖。谁先抢到锁谁持有，
// 后到的进程不接 Hub、只提示原因。
type Holder struct {
	f *os.File
}

// DefaultLockPath 是单实例锁的位置，跟凭据放一起。
func DefaultLockPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	return filepath.Join(home, ".feishu-mcp", "hub.lock")
}

// AcquireHub 尝试独占飞书长连接。
// 返回的 Holder 在进程退出前不要 Close；拿不到时 error 说明被谁占着。
func AcquireHub(path string) (*Holder, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultLockPath()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("飞书锁目录：%w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("飞书锁文件：%w", err)
	}
	ok, err := tryLockFile(f)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("飞书锁：%w", err)
	}
	if !ok {
		who, _ := os.ReadFile(path)
		f.Close()
		if owner := strings.TrimSpace(string(who)); owner != "" {
			return nil, fmt.Errorf("飞书已被 %s 占用", owner)
		}
		return nil, fmt.Errorf("飞书已被另一个进程占用")
	}
	// 锁住了才写持有者名字，拿不到锁的进程读到的就是当前持有者。
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(holderName()), 0)
	return &Holder{f: f}, nil
}

// Close 释放锁。进程退出时内核也会释放，这里显式写一遍便于排查。
func (h *Holder) Close() {
	if h == nil || h.f == nil {
		return
	}
	_ = h.f.Truncate(0)
	_ = unlockFile(h.f)
	_ = h.f.Close()
	h.f = nil
}

// holderName 拼一个能认出来源的持有者名字。
func holderName() string {
	if len(os.Args) == 0 {
		return "另一个进程"
	}
	return filepath.Base(os.Args[0]) + " (pid " + strconv.Itoa(os.Getpid()) + ")"
}
