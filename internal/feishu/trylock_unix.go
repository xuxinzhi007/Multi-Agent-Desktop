//go:build !windows

package feishu

import (
	"os"
	"syscall"
)

// tryLockFile 非阻塞地抢独占锁。抢不到说明有别的进程开着。
func tryLockFile(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
		return false, nil
	}
	return false, err
}
