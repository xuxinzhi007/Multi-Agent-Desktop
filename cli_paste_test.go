package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/llm"
)

var testPastePNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4,
	0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82,
}

func stubClipboardPNG(t *testing.T, raw []byte) {
	t.Helper()
	oldFile := readClipboardImageFile
	readClipboardImageFile = func() (string, error) { return "", nil }
	t.Cleanup(func() { readClipboardImageFile = oldFile })
	oldImg := readClipboardImage
	readClipboardImage = func() ([]byte, string, error) { return raw, "image/png", nil }
	t.Cleanup(func() { readClipboardImage = oldImg })
}

func TestCLIPasteHotkeysAndEmptyBracketedPasteAttach(t *testing.T) {
	stubClipboardPNG(t, testPastePNG)
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetImageDir(t.TempDir())
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 120, 28
	m.layout()

	// Alt+V：Windows Terminal 不会截走这个键，应直接读系统剪贴板。
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'v'}, Alt: true})
	if len(m.draftImages) != 1 || len(m.draftImages[0].data) == 0 {
		t.Fatalf("Alt+V 应附加带像素的附图，got %+v", m.draftImages)
	}
	if !strings.Contains(m.View(), "附图 #1") {
		t.Fatalf("Alt+V 后应显示附图条：\n%s", m.View())
	}
	m.removeDraftImageByID(m.draftImages[0].id)

	// 空的 bracketed paste：模拟 Windows Terminal 贴图时只送来一段空粘贴。
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{}, Paste: true})
	if len(m.draftImages) != 1 || len(m.draftImages[0].data) == 0 {
		t.Fatalf("空 bracketed paste 应探测剪贴板并附加图片，got %+v", m.draftImages)
	}
}

func TestTakePromptImagesSendsBytesNotPlaceholder(t *testing.T) {
	stubClipboardPNG(t, testPastePNG)
	mgr := agent.NewManager(llm.Config{Provider: "qoder", Model: "DeepSeek-V4-Pro"}, func(string, any) {})
	mgr.SetImageDir(t.TempDir())
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 120, 28
	m.layout()

	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlV})
	if len(m.draftImages) != 1 {
		t.Fatal("expected a draft image")
	}
	wantBytes := append([]byte(nil), m.draftImages[0].data...)

	prompt, blocks, label, err := m.takePromptImages("[Image #1] 帮我看下这张截图")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(prompt, "[Image #") {
		t.Fatalf("发给模型的正文不应再带内部占位符：%q", prompt)
	}
	if !strings.Contains(prompt, "帮我看下这张截图") {
		t.Fatalf("正文应保留用户说明：%q", prompt)
	}
	if len(blocks) != 1 || len(blocks[0].Data) == 0 {
		t.Fatalf("必须交出带像素的 Block，got %+v", blocks)
	}
	if string(blocks[0].Data) != string(wantBytes) {
		t.Fatal("Block.Data 与粘贴的像素不一致")
	}
	if strings.Contains(label, "[Image #") {
		t.Fatalf("转录不应展示占位符：%q", label)
	}
	if !strings.Contains(label, "附图 ×1") || !strings.Contains(label, "将发送图片字节") {
		t.Fatalf("转录应明确这是附图且会发送字节：%q", label)
	}

	// Qoder 曾只把图放在顶层 image_urls、消息里只留占位符。这里必须在 messages 里看到像素。
	raw, err := llm.ProviderWireJSON("qoder", "DeepSeek-V4-Pro", []llm.Message{{
		Role:    "user",
		Content: prompt,
		Blocks:  blocks,
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertQoderMessagesCarryImageBytes(t, raw, wantBytes)
}

func TestConsumeDraftImagesRejectsEmptyPixels(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetImageDir(t.TempDir())
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.draftImages = []draftImage{{id: 2, path: `C:\fake\paste-2.png`, mime: "image/png"}}
	_, _, err := m.consumeDraftImages()
	if err == nil {
		t.Fatal("没有像素的附图必须拒绝发送，不能只凭路径或 [Image #2] 占位符放行")
	}
	if !strings.Contains(err.Error(), "没有像素") {
		t.Fatalf("err = %v", err)
	}
}

func TestSlashPasteIsFallbackNotRequiredGesture(t *testing.T) {
	help := slashHelp(cliSlashCommands())
	if !strings.Contains(help, "Ctrl+V / Alt+V 贴图") {
		t.Fatalf("帮助应把 Ctrl+V / Alt+V 当作主贴图手势：\n%s", help)
	}
	if strings.Contains(help, "Ctrl+V /paste 贴图") {
		t.Fatal("不应再把 /paste 写成主贴图手势")
	}
	var hint string
	for _, c := range cliSlashCommands() {
		if c.Name == "/paste" {
			hint = c.Hint
		}
	}
	if !strings.Contains(hint, "备用") {
		t.Fatalf("/paste 提示应说明它只是备用：%q", hint)
	}
}

func assertQoderMessagesCarryImageBytes(t *testing.T, raw, png []byte) {
	t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	wireMsgs, _ := parsed["messages"].([]any)
	blob, err := json.Marshal(wireMsgs)
	if err != nil {
		t.Fatal(err)
	}
	s := string(blob)
	b64 := base64.StdEncoding.EncodeToString(png)
	if !strings.Contains(s, `"image_url"`) || !strings.Contains(s, b64) {
		t.Fatalf("messages 必须带 image_url 和像素，不能只用占位符：%s", s)
	}
}
