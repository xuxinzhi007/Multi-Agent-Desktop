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

func TestClassifySteerRedirectWhenUnsureOrCorrecting(t *testing.T) {
	redirects := []string{
		"先别跑那个",
		"不要这样做",
		"停一下，改用另一个方案",
		"取消刚才那个文件改动",
		"改成用 Python 写",
		"先改方向",
		"这个用另一套实现",
		"继续，但不要改测试",
		"",
		"   ",
	}
	for _, s := range redirects {
		if got := ClassifySteer(s); got != SteerRedirect {
			t.Errorf("ClassifySteer(%q) = %q, want redirect", s, got)
		}
	}
}

func TestClassifySteerAsideStatusAndPrefixedQuestions(t *testing.T) {
	asides := []string{
		"现在在干什么？",
		"跑到哪了",
		"进度如何",
		"还要多久？",
		"你在做什么",
		"顺便问一下现在几点了？",
		"先问一下这个函数是干什么的？",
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
}

func TestSteerAckTexts(t *testing.T) {
	if SteerAck(SteerStop) != "插话：已停止当前工作和相关子会话。" {
		t.Fatal(SteerAck(SteerStop))
	}
	if SteerAck(SteerAside) != "插话：先回答你这句，后台工作继续。" {
		t.Fatal(SteerAck(SteerAside))
	}
	if SteerAck(SteerRedirect) != "插话：已接管当前这一轮，按你的新说明继续。" {
		t.Fatal(SteerAck(SteerRedirect))
	}
}
