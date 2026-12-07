package tool

import "strings"

// HostStop 判断这次失败是环境没跑起来。检查循环、报告和命令输出都读这一处。
// status 为 blocked（进程读不了工作区）或 environment（磁盘满、命令不存在）。
func HostStop(detail string) (status, reason string) {
	switch {
	case strings.Contains(detail, "operation not permitted") || strings.Contains(detail, "读不了工作区") || strings.Contains(detail, "读不了工作目录"):
		return "blocked", "当前进程读不了工作区（operation not permitted），检查没有跑起来。这不是这次改动的编译失败。"
	case strings.Contains(detail, "no space left on device") || strings.Contains(detail, "ENOSPC") || strings.Contains(detail, "磁盘满"):
		return "environment", "磁盘满了，检查没有跑完。这不是这次改动的编译失败。"
	case strings.Contains(detail, "executable file not found") || strings.Contains(detail, "command not found") || strings.Contains(detail, "命令不存在"):
		return "environment", "检查要用的命令不存在。这不是这次改动的编译失败。"
	default:
		return "", ""
	}
}
