package main

import (
	"encoding/json"

	"multi-agent-desktop/internal/wire"
)

// payloadMap 把事件负载统一成 map[string]any。
//
// 为什么需要它：事件负载有两条来源。发送端改造后传的是 wire 结构体，
// 而存量消费点（cli_tui / headless / cli_attach / gateway）写的是
// `data.(map[string]any)` 再逐 key 取值。如果只改发送端不改消费点，
// 那些断言会全部失败并静默走空值分支——界面只是少东西，不报错。
//
// 这个函数让两种负载都能读：本身就是 map 就原样返回；是结构体就
// 过一遍 JSON 转成 map（字段名与线上协议一致，json tag 生效）。
//
// 代价是结构体路径多一次序列化。所以消费点应优先用强类型断言
// （`data.(DeltaEvent)`），只有确实要按 key 动态取值的存量代码才用它。
func payloadMap(data any) map[string]any {
	if m, ok := data.(map[string]any); ok {
		return m
	}
	if data == nil {
		return nil
	}
	buf, err := json.Marshal(data)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(buf, &m); err != nil {
		return nil
	}
	return m
}

// payloadString 读一个字符串字段，兼容 map 与结构体两种负载。
func payloadString(data any, key string) string {
	if m := payloadMap(data); m != nil {
		if s, ok := m[key].(string); ok {
			return s
		}
	}
	return ""
}

// payloadInt 读一个整数字段，兼容 map 与结构体两种负载。
//
// 结构体经 JSON 往返后数字是 float64，所以统一走 wire.AnyToInt，
// 不能用裸 .(int)——那正是这次修掉的那批丢字段缺陷的成因。
func payloadInt(data any, key string) int {
	if m := payloadMap(data); m != nil {
		if v, ok := m[key]; ok {
			return wire.AnyToInt(v)
		}
	}
	return 0
}
