package proc

import (
	"sync/atomic"
	"time"
)

// DefaultTimeout 是 bash 和界面上手动执行的命令的默认墙钟上限。
// 到点会杀整个进程组，并带上已经打出来的输出返回。
const DefaultTimeout = 120 * time.Second

var defaultTimeoutNs atomic.Int64

// SetDefaultTimeout 设置进程内默认命令超时，供 config.json 的
// commandTimeoutMs 或 MAD_COMMAND_TIMEOUT_MS 在启动时写入。
// d <= 0 时回到 DefaultTimeout。返回设置之前的生效值，方便测试还原。
func SetDefaultTimeout(d time.Duration) time.Duration {
	prev := CurrentDefaultTimeout()
	if d <= 0 {
		d = DefaultTimeout
	}
	defaultTimeoutNs.Store(int64(d))
	return prev
}

// CurrentDefaultTimeout 返回当前进程默认命令超时。
func CurrentDefaultTimeout() time.Duration {
	if v := defaultTimeoutNs.Load(); v > 0 {
		return time.Duration(v)
	}
	return DefaultTimeout
}

// EffectiveTimeout 把调用方给出的显式上限收成实际时长：
// 大于 0 用显式值，否则用当前默认（通常是 120 秒）。
func EffectiveTimeout(explicit time.Duration) time.Duration {
	if explicit > 0 {
		return explicit
	}
	return CurrentDefaultTimeout()
}
