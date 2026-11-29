package agent

import "testing"

func TestClassifySteerStopPhrases(t *testing.T) {
	stops := []string{
		"停止", "停下", "停一下", "停下来", "先停", "别跑了", "取消",
		"取消任务", "中止", "终止", "stop", "STOP", "Stop.", "halt",
		"cancel", "abort", "请停止。", "停止吧", "不要继续了",
	}
	for _, s := range stops {
		if got := ClassifySteer(s); got != SteerStop {
			t.Errorf("ClassifySteer(%q) = %q, want stop", s, got)
		}
	}
}

func TestClassifySteerStopAllPhrases(t *testing.T) {
	alls := []string{
		"全部停止", "全部停下", "全部停掉", "全都停止", "停止全部",
		"停止所有", "取消全部", "stop all", "STOP ALL", "stop everything",
		"请全部停止", "把全部停掉",
	}
	for _, s := range alls {
		if got := ClassifySteer(s); got != SteerStopAll {
			t.Errorf("ClassifySteer(%q) = %q, want stop_all", s, got)
		}
	}
	if got := ClassifySteer("停止"); got != SteerStop {
		t.Errorf("ClassifySteer(%q) = %q, want stop (focused only)", "停止", got)
	}
}

func TestClassifySteerRedirectWhenCorrectingOrContinuing(t *testing.T) {
	redirects := []string{
		"先别跑那个",
		"不要这样做",
		"不要这样",
		"停一下，改用另一个方案",
		"取消刚才那个文件改动",
		"改成用 Python 写",
		"先改方向",
		"继续，但不要改测试",
		"重做这一步",
		"继续",
		"请继续",
		"",
		"   ",
	}
	for _, s := range redirects {
		if got := ClassifySteer(s); got != SteerRedirect {
			t.Errorf("ClassifySteer(%q) = %q, want redirect", s, got)
		}
	}
}

func TestClassifySteerAsideStatusPrefixedAndQuestions(t *testing.T) {
	asides := []string{
		"现在在干什么？",
		"跑到哪了",
		"进度如何",
		"还要多久？",
		"你在做什么",
		"顺便问一下现在几点了？",
		"先问一下这个函数是干什么的？",
		"这个函数是干什么的？",
		"为什么要用这个方案",
		"这个方案可行吗",
		"what is this function doing",
		"还能用吗？",
	}
	for _, s := range asides {
		if got := ClassifySteer(s); got != SteerAside {
			t.Errorf("ClassifySteer(%q) = %q, want aside", s, got)
		}
	}
}

func TestClassifySteerAsideDoesNotOverrideCorrection(t *testing.T) {
	if got := ClassifySteer("顺便问一下，要不要改成用 Python？"); got != SteerRedirect {
		t.Errorf("got %q, want redirect", got)
	}
	if got := ClassifySteer("不要这样吗？"); got != SteerRedirect {
		t.Errorf("got %q, want redirect", got)
	}
}

func TestClassifySteerNewJobWhenSubstantialTask(t *testing.T) {
	jobs := []string{
		"另外给 README 补一段说明",
		"另外帮我写单测",
		"这个用另一套实现",
		"先去修一下登录超时",
		"帮我审查这些改动",
		"fix the flaky tests in isolation",
	}
	for _, s := range jobs {
		if got := ClassifySteer(s); got != SteerJob {
			t.Errorf("ClassifySteer(%q) = %q, want job", s, got)
		}
	}
}

func TestSteerAckTexts(t *testing.T) {
	if SteerAck(SteerStop) != "已停止当前这一轮。" {
		t.Fatal(SteerAck(SteerStop))
	}
	if SteerAck(SteerStopAll) != "已停止当前工作和相关子会话。" {
		t.Fatal(SteerAck(SteerStopAll))
	}
	if SteerAck(SteerAside) != "插话：先回答你这句，后台工作继续。" {
		t.Fatal(SteerAck(SteerAside))
	}
	if SteerAck(SteerRedirect) != "插话：已接管当前这一轮，按你的新说明继续。" {
		t.Fatal(SteerAck(SteerRedirect))
	}
	got := SteerAckDetail(SteerJob, "后台任务")
	if got != "插话：已把这件新任务放到后台会话「后台任务」里跑，当前工作继续。用会话标签或 /agents 后台任务 可以进去。" {
		t.Fatal(got)
	}
}
