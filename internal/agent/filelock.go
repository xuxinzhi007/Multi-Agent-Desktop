package agent

import "os"

// withStoreLock 给 agents.json 加跨进程互斥锁，包住 JSON 回退路径的读-合并-写，
// 以及首次把 JSON 迁进 sessions.db 的过程。锁文件是 store + ".lock"。
// 迁完之后的正式读写走 SQLite 事务，不再用这把锁。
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
