package main

// cli_newsession_test.go 验证 /new 真的把视图切到新会话：
// 旧版只改 m.agentID，旧转录还留在屏幕上，用户以为新会话"丢了"。

import (
	"strings"
	"testing"
)

func TestCmdNewClearsOldTranscript(t *testing.T) {
	m := burstTestModel(t)
	oldID := m.agentID
	// 旧会话里留一条可辨认的转录。
	m.cells = append(m.cells, transcriptCell{kind: cellUser, role: "你", raw: "旧会话的标志性内容 XYZ", done: true})
	m.rebuildViewport(false)
	m.layout()
	if !strings.Contains(m.View(), "旧会话的标志性内容 XYZ") {
		t.Fatal("前置：旧转录应可见")
	}

	out := m.cmdNew("全新会话")
	if m.agentID == oldID {
		t.Fatal("/new 应切到新会话 ID")
	}
	if !strings.Contains(out, "全新会话") {
		t.Fatalf("应回报新会话名：%q", out)
	}
	// 关键：旧转录必须从屏幕上消失，否则用户以为新会话丢了。
	if strings.Contains(m.View(), "旧会话的标志性内容 XYZ") {
		t.Fatalf("/new 后旧转录应被清掉：\n%s", m.View())
	}
}