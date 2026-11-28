package agent

import "os"

// withStoreLock 给 agents.json 加跨进程互斥锁，包住读-合并-写。
// 锁文件是 store + ".lock"。拿不到锁时返回错误，不写半份数据。
func withStoreLock(store string, fn func() error) error {
	if store == "" {
		return fn()
	}
	f, err := os.OpenFile(store+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := lockFile(f); err != nil {
		return err
	}
	defer unlockFile(f)
	return fn()
}
