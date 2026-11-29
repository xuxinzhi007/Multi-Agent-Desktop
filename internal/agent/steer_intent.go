package agent

import (
	"strings"
	"unicode"
)

// SteerKind 是用户在一轮还在跑时插话的意图。
// 分类从保守出发：说不准是不是在改任务时，按接管处理，避免「不要这样做」被当成旁问继续跑。
type SteerKind string

const (
	SteerRedirect SteerKind = "redirect"
	SteerStop     SteerKind = "stop"
	SteerAside    SteerKind = "aside"
)

// ClassifySteer 判断一句插话是停下、接管，还是旁边问一句。
func ClassifySteer(text string) SteerKind {
	s := normalizeSteer(text)
	if s == "" {
		return SteerRedirect
	}
	if isSteerStop(s) {
		return SteerStop
	}
	if isSteerAside(s) {
		return SteerAside
	}
	return SteerRedirect
}

// SteerAck 是插话被接住时立刻给用户看的那一句，说明实际发生了什么。
func SteerAck(kind SteerKind) string {
	switch kind {
	case SteerStop:
		return "插话：已停止当前工作和相关子会话。"
	case SteerAside:
		return "插话：先回答你这句，后台工作继续。"
	default:
		return "插话：已接管当前这一轮，按你的新说明继续。"
	}
}

func normalizeSteer(text string) string {
	s := strings.TrimSpace(text)
	s = strings.ReplaceAll(s, "\u3000", " ")
	s = strings.Join(strings.Fields(s), " ")
	s = strings.TrimRightFunc(s, func(r rune) bool {
		return unicode.IsPunct(r) || unicode.IsSpace(r)
	})
	return strings.ToLower(s)
}

func isSteerStop(s string) bool {
	candidates := []string{s, strings.TrimSpace(strings.TrimPrefix(s, "请"))}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		for _, p := range steerStopPhrases {
			if c == p {
				return true
			}
		}
	}
	return false
}

var steerStopPhrases = []string{
	"停止", "停下", "停下来", "停一下", "先停", "先停下", "先停一下", "先停下来",
	"停", "停掉", "停掉它", "停掉这个", "停掉这一轮", "停止吧", "停下吧",
	"停止当前", "停止这一轮", "停止这轮", "停止现在的", "停止当前工作",
	"停止当前这一轮", "把这个停掉", "把这一轮停掉",
	"别跑了", "不要再跑了", "不要继续了", "别继续了", "不用再跑了",
	"别做了", "不要做了", "先别跑了",
	"取消", "取消任务", "取消这一轮", "取消这轮", "取消当前",
	"中止", "终止", "中止任务", "终止任务",
	"stop", "halt", "cancel", "abort", "please stop", "stop please",
	"stop it", "stop this", "stop now",
}

func isSteerAside(s string) bool {
	if hasSteerCorrection(s) {
		return false
	}
	if isSteerStatusQuestion(s) {
		return true
	}
	body, ok := trimAsidePrefix(s)
	if !ok {
		return false
	}
	// 带「顺便问一下」这类前缀、又没有改任务的措辞，就按旁问处理。
	// 归一化会去掉句末问号，所以这里不再依赖问号。
	if body == "" || hasSteerCorrection(body) {
		return false
	}
	return true
}

func trimAsidePrefix(s string) (string, bool) {
	prefixes := []string{
		"顺便问一下", "顺便问一句", "顺便问下", "顺便问",
		"对了问一下", "对了问一句", "对了问下",
		"先问一下", "先问一句", "先问下",
		"问一句", "问一下",
		"这个先不用改，我问一下", "这个先不用管，我问一下",
		"先不用改，我问一下", "先不用管，我问一下",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			rest := strings.TrimSpace(strings.TrimPrefix(s, p))
			rest = strings.TrimLeft(rest, "，,：: ")
			return rest, true
		}
	}
	return s, false
}

func isSteerStatusQuestion(s string) bool {
	status := []string{
		"现在在干什么", "现在在做什么", "现在在干嘛", "现在干什么", "现在做什么", "现在干嘛",
		"你在干什么", "你在做什么", "你在干嘛", "在干什么", "在做什么",
		"跑到哪了", "跑到哪儿了", "做到哪了", "做到哪儿了", "进行到哪了", "进行到哪儿了",
		"现在跑到哪了", "现在做到哪了",
		"进度如何", "进度怎么样", "进度怎样", "状态如何", "状态怎么样",
		"还要多久", "还要多长时间", "还要多少时间",
		"完了吗", "好了吗", "还在跑吗", "还在吗", "还在做吗", "做完了吗",
		"现在怎么样了", "怎么样了", "怎样了",
	}
	q := strings.TrimRight(s, "？?")
	for _, p := range status {
		if q == p || s == p {
			return true
		}
	}
	return false
}

func hasSteerCorrection(s string) bool {
	needles := []string{
		"不要这样做", "不要这么做", "别这样做", "别这么做",
		"改成", "改用", "改一下", "改成用", "换成", "换用",
		"重新", "重做", "重来", "再做一遍",
		"应该", "先别", "不要改", "别写", "不要写",
		"删掉", "删除", "方向", "不要跑那个", "别跑那个", "先别跑",
		"停止写", "不要继续改", "别继续改", "不要再用", "不要用这个",
	}
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}
