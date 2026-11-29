package agent

import (
	"fmt"
	"strings"
	"unicode"
)

// SteerKind 是用户在一轮还在跑时插话的意图。
// 分类原则：能明确识别的停下、旁问、改方向先分开；其余像新任务的，
// 开到后台子会话，而不是默认接管当前这一轮。
type SteerKind string

const (
	SteerRedirect SteerKind = "redirect"
	SteerStop     SteerKind = "stop"
	SteerStopAll  SteerKind = "stop_all"
	SteerAside    SteerKind = "aside"
	SteerJob      SteerKind = "job"
)

// ClassifySteer 判断一句插话是停下、全部停止、旁问、接管，还是开一件后台任务。
func ClassifySteer(text string) SteerKind {
	raw := strings.TrimSpace(text)
	s := normalizeSteer(text)
	if s == "" {
		return SteerRedirect
	}
	if isSteerStopAll(s) {
		return SteerStopAll
	}
	if isSteerStop(s) {
		return SteerStop
	}
	if isSteerAside(s, raw) {
		return SteerAside
	}
	if hasSteerCorrection(s) || isSteerContinue(s) || isSteerPartialCancel(s) {
		return SteerRedirect
	}
	return SteerJob
}

// SteerAck 是插话被接住时立刻给用户看的那一句，说明实际发生了什么。
func SteerAck(kind SteerKind) string {
	return SteerAckDetail(kind, "")
}

// SteerAckDetail 在需要时带上后台会话名等补充信息。
func SteerAckDetail(kind SteerKind, detail string) string {
	switch kind {
	case SteerStop:
		return "已停止当前这一轮。"
	case SteerStopAll:
		return "已停止当前工作和相关子会话。"
	case SteerAside:
		return "插话：先回答你这句，后台工作继续。"
	case SteerJob:
		name := strings.TrimSpace(detail)
		if name != "" {
			return fmt.Sprintf("插话：已把这件新任务放到后台会话「%s」里跑，当前工作继续。用会话标签或 /agents %s 可以进去。", name, name)
		}
		return "插话：已把这件新任务放到后台会话里跑，当前工作继续。"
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

func isSteerStopAll(s string) bool {
	candidates := []string{s, strings.TrimSpace(strings.TrimPrefix(s, "请"))}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		for _, p := range steerStopAllPhrases {
			if c == p || strings.Contains(c, p) {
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

var steerStopAllPhrases = []string{
	"全部停止", "全部停下", "全部停下来", "全部停掉", "全部取消",
	"全都停止", "全都停下", "全都停下来", "全都停掉",
	"停止全部", "停止所有", "停掉全部", "停掉所有", "取消全部", "取消所有",
	"所有都停", "全都别跑了", "全部别跑了", "把全部停掉", "把所有都停掉",
	"stop all", "stop everything", "cancel all", "abort all",
	"please stop all", "stop all please",
}

func isSteerAside(s, raw string) bool {
	if hasSteerCorrection(s) {
		return false
	}
	if isSteerStateQuestion(s, raw) {
		return true
	}
	body, ok := trimAsidePrefix(s)
	if ok {
		if body == "" || hasSteerCorrection(body) {
			return false
		}
		return true
	}
	return isSteerQuestion(s, raw)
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

// IsSteerStateQuestion 是在场或进度这类可以凭真实运行状态直接回答、不必再调模型的插话。
func IsSteerStateQuestion(text string) bool {
	raw := strings.TrimSpace(text)
	return isSteerStateQuestion(normalizeSteer(text), raw)
}

func isSteerStateQuestion(s, raw string) bool {
	return isSteerPresenceQuestion(s) || isSteerStatusQuestion(s) || isSteerGitChangeQuestion(s) || isSteerCheckQuestion(s)
}

func isSteerPresenceQuestion(s string) bool {
	q := strings.TrimRight(s, "？?")
	shorts := []string{
		"在吗", "你在吗", "还在吗", "还在不在", "你还在吗", "现在还在吗",
		"在不在", "你在不在", "还在工作吗", "还在忙吗", "你还在忙吗",
	}
	for _, p := range shorts {
		if q == p || s == p {
			return true
		}
	}
	needles := []string{
		"能看到我的消息", "还能看到我的消息", "看到我的消息", "收到我的消息", "收到这条消息", "收到这条",
		"还能看到我吗", "能看到我吗", "看得到我", "看得见我", "能看见我",
		"听得到我", "听得见我", "能听到我", "听得到吗",
		"can you see me", "can you see my message", "can you hear me",
		"are you there", "are you still there", "you still there", "still there",
	}
	for _, p := range needles {
		if strings.Contains(s, p) || strings.Contains(q, p) {
			return true
		}
	}
	return false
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
	stems := []string{
		"跑到哪", "跑到哪儿", "做到哪", "做到哪儿", "进行到哪", "进行到哪儿",
		"现在在干什么", "现在在做什么", "现在在干嘛",
		"你在干什么", "你在做什么", "你在干嘛",
		"进度如何", "进度怎么样", "进度怎样",
		"还要多久", "还要多长时间",
		"还在跑吗", "还在做吗", "做完了吗",
	}
	for _, p := range stems {
		if strings.Contains(q, p) || strings.Contains(s, p) {
			return true
		}
	}
	return false
}

func isSteerGitChangeQuestion(s string) bool {
	q := strings.TrimRight(s, "？?")
	needles := []string{
		"git 改动", "git改动", "git 的改动", "git变更", "git 变更",
		"未提交", "本地改动", "工作区改动", "仓库改动",
		"can you see my git", "git changes", "local changes", "uncommitted",
	}
	for _, p := range needles {
		if strings.Contains(s, p) || strings.Contains(q, p) {
			return true
		}
	}
	sees := strings.Contains(q, "能看到") || strings.Contains(q, "看得见") || strings.Contains(q, "看得到") ||
		strings.Contains(q, "能看见") || strings.Contains(q, "看到我的") || strings.Contains(q, "看到了")
	about := strings.Contains(q, "改动") || strings.Contains(q, "git") || strings.Contains(q, "仓库") ||
		strings.Contains(q, "工作区") || strings.Contains(q, "代码")
	if sees && about {
		return true
	}
	if strings.Contains(q, "改动") && (strings.Contains(q, "有没有") || strings.Contains(q, "有哪些") || strings.Contains(q, "git")) {
		return true
	}
	return false
}

func isSteerCheckQuestion(s string) bool {
	q := strings.TrimRight(s, "？?")
	stems := []string{
		"检查情况", "检查进度", "检查得怎么样", "检查怎样了", "检查怎么样了",
		"验证情况", "验证进度", "现在的检查",
		"check status", "what's the check", "what is the check",
	}
	for _, p := range stems {
		if strings.Contains(q, p) || strings.Contains(s, p) {
			return true
		}
	}
	return false
}

func isSteerQuestion(s, raw string) bool {
	if strings.ContainsAny(raw, "?？") {
		return true
	}
	markers := []string{
		"为什么", "什么", "怎么", "如何", "是不是", "能不能", "可不可以",
		"哪个", "哪些", "哪里", "哪儿", "吗", "呢",
	}
	for _, p := range markers {
		if strings.Contains(s, p) {
			return true
		}
	}
	for _, p := range []string{"what ", "what'", "why ", "how ", "when ", "where ", "who ", "is ", "are ", "do ", "does ", "can ", "could ", "would "} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func isSteerContinue(s string) bool {
	phrases := []string{
		"继续", "继续吧", "请继续", "接着做", "接着干", "接着来",
		"go on", "continue", "keep going",
	}
	for _, p := range phrases {
		if s == p {
			return true
		}
	}
	return false
}

func isSteerPartialCancel(s string) bool {
	if isSteerStop(s) || isSteerStopAll(s) {
		return false
	}
	return strings.HasPrefix(s, "取消") || strings.HasPrefix(s, "cancel ")
}

func hasSteerCorrection(s string) bool {
	needles := []string{
		"不要这样做", "不要这么做", "别这样做", "别这么做",
		"改成", "改用", "改一下", "改成用", "换成", "换用",
		"重新", "重做", "重来", "再做一遍",
		"应该", "先别", "不要改", "别写", "不要写",
		"删掉", "删除", "方向", "不要跑那个", "别跑那个", "先别跑",
		"停止写", "不要继续改", "别继续改", "不要再用", "不要用这个",
		"不要这样", "别这样",
	}
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}
