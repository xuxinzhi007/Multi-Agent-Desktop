package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseSemverAndLess(t *testing.T) {
	if !versionLess("v0.1.0", "v0.2.0") {
		t.Fatal("0.1.0 应小于 0.2.0")
	}
	if versionLess("v0.2.0", "v0.2.0") || versionLess("v0.3.0", "v0.2.0") {
		t.Fatal("相同或更新的版本不应算有更新")
	}
	if versionLess("dev", "v0.2.0") || versionLess("v0.1.0", "nope") {
		t.Fatal("非版本号不参与比较")
	}
}

func TestMadAssetName(t *testing.T) {
	got, err := madAssetName("windows", "amd64")
	if err != nil || got != "mad_windows_amd64.exe" {
		t.Fatalf("windows: %s %v", got, err)
	}
	for _, tc := range []struct{ os, arch, name string }{
		{"darwin", "amd64", "mad_darwin_amd64"},
		{"darwin", "arm64", "mad_darwin_arm64"},
		{"linux", "amd64", "mad_linux_amd64"},
	} {
		got, err = madAssetName(tc.os, tc.arch)
		if err != nil || got != tc.name {
			t.Fatalf("%s/%s: %s %v", tc.os, tc.arch, got, err)
		}
	}
	if _, err := madAssetName("windows", "386"); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("32 位应拒绝：%v", err)
	}
}

func TestReleaseCommandOnlyWhenAlone(t *testing.T) {
	if parseCLI("mad", []string{"version"}).releaseCommand() != "version" {
		t.Fatal("mad version 应是版本命令")
	}
	if parseCLI("mad.exe", []string{"update"}).releaseCommand() != "update" {
		t.Fatal("mad update 应是更新命令")
	}
	if parseCLI("go", []string{"-headless", "version"}).releaseCommand() != "version" {
		t.Fatal("go run . -headless version 也应识别")
	}
	if parseCLI("mad", []string{"-p", "version"}).releaseCommand() != "" {
		t.Fatal("-p 的 version 是提问，不是命令")
	}
	if parseCLI("mad", []string{"version", "一下"}).releaseCommand() != "" {
		t.Fatal("带任务的 version 应进对话")
	}
	if !parseCLI("mad", []string{"version"}).Headless {
		t.Fatal("mad version 仍是命令行")
	}
}

func TestVersionDevDoesNotDial(t *testing.T) {
	dialed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dialed = true
		http.NotFound(w, r)
	}))
	defer srv.Close()
	var out strings.Builder
	code := executeReleaseCommand(context.Background(), releaseOpts{
		Version: "dev",
		Client:  releaseClient{Base: srv.URL, Repo: githubReleaseRepo, HTTP: srv.Client()},
		Out:     &out,
	}, "version")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if dialed {
		t.Fatal("dev 不应访问网络")
	}
	text := out.String()
	if !strings.Contains(text, "mad dev") || !strings.Contains(text, releaseDevSentence) {
		t.Fatalf("文案：%q", text)
	}
}

func TestVersionPrintsUpdateCommand(t *testing.T) {
	srv := releaseServer(t, "v0.2.0", "mad_windows_amd64.exe", []byte("new"), true)
	defer srv.Close()
	var out strings.Builder
	code := executeReleaseCommand(context.Background(), releaseOpts{
		Version: "v0.1.0",
		GOOS:    "windows",
		GOARCH:  "amd64",
		Client:  releaseClient{Base: srv.URL, Repo: githubReleaseRepo, HTTP: srv.Client()},
		Out:     &out,
	}, "version")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "mad v0.1.0") || !strings.Contains(out.String(), "有新版本 v0.2.0，更新：mad update") {
		t.Fatalf("文案：%q", out.String())
	}
}

func TestUpdateReplacesWhenChecksumMatches(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "mad.exe")
	if err := os.WriteFile(dest, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("new-binary")
	srv := releaseServer(t, "v0.2.0", "mad_linux_amd64", payload, true)
	defer srv.Close()
	var out strings.Builder
	code := executeReleaseCommand(context.Background(), releaseOpts{
		Version:     "v0.1.0",
		GOOS:        "linux",
		GOARCH:      "amd64",
		ExePath:     dest,
		InstallPath: dest,
		Client:      releaseClient{Base: srv.URL, Repo: githubReleaseRepo, HTTP: srv.Client()},
		Out:         &out,
	}, "update")
	if code != 0 {
		t.Fatalf("exit %d %s", code, out.String())
	}
	if !strings.Contains(out.String(), "已更新到 v0.2.0，重新打开 mad") {
		t.Fatalf("文案：%q", out.String())
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("新文件 %q %v", got, err)
	}
	if _, err := os.Stat(dest + ".old"); err != nil {
		t.Fatal("旧文件应留成 .old")
	}
}

func TestUpdateKeepsFileWhenChecksumMismatch(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "mad.exe")
	if err := os.WriteFile(dest, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := releaseServer(t, "v0.2.0", "mad_linux_amd64", []byte("new-binary"), false)
	defer srv.Close()
	var errOut strings.Builder
	code := executeReleaseCommand(context.Background(), releaseOpts{
		Version:     "v0.1.0",
		GOOS:        "linux",
		GOARCH:      "amd64",
		ExePath:     dest,
		InstallPath: dest,
		Client:      releaseClient{Base: srv.URL, Repo: githubReleaseRepo, HTTP: srv.Client()},
		Err:         &errOut,
	}, "update")
	if code == 0 || !strings.Contains(errOut.String(), "校验和不对") {
		t.Fatalf("exit %d %s", code, errOut.String())
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "old" {
		t.Fatalf("原文件应还在：%q %v", got, err)
	}
}

func TestUpdateRefusesOutsideInstallDir(t *testing.T) {
	dialed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dialed = true
	}))
	defer srv.Close()
	var out strings.Builder
	code := executeReleaseCommand(context.Background(), releaseOpts{
		Version:     "v0.1.0",
		ExePath:     filepath.Join(t.TempDir(), "mad.exe"),
		InstallPath: filepath.Join(t.TempDir(), "other", "mad.exe"),
		Client:      releaseClient{Base: srv.URL, Repo: githubReleaseRepo, HTTP: srv.Client()},
		Out:         &out,
	}, "update")
	if code != 0 || strings.TrimSpace(out.String()) != releaseDevSentence {
		t.Fatalf("exit %d %q", code, out.String())
	}
	if dialed {
		t.Fatal("不在安装目录不应下载")
	}
}

func TestUpdateAlreadyLatest(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "mad")
	if err := os.WriteFile(dest, []byte("same"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := releaseServer(t, "v0.1.0", "mad_linux_amd64", []byte("unused"), true)
	defer srv.Close()
	var out strings.Builder
	code := executeReleaseCommand(context.Background(), releaseOpts{
		Version:     "v0.1.0",
		GOOS:        "linux",
		GOARCH:      "amd64",
		ExePath:     dest,
		InstallPath: dest,
		Client:      releaseClient{Base: srv.URL, Repo: githubReleaseRepo, HTTP: srv.Client()},
		Out:         &out,
	}, "update")
	if code != 0 || strings.TrimSpace(out.String()) != "已经是最新的 v0.1.0" {
		t.Fatalf("exit %d %q", code, out.String())
	}
	got, _ := os.ReadFile(dest)
	if string(got) != "same" {
		t.Fatalf("不应替换：%q", got)
	}
}

func TestFormatStartup(t *testing.T) {
	if formatStartup("dev", false, "v0.2.0", true) != "" {
		t.Fatal("开发构建不打启动行")
	}
	if formatStartup("v0.1.0", true, "v0.2.0", true) != "mad v0.1.0" {
		t.Fatal("一次性提问不报更新")
	}
	if formatStartup("v0.1.0", false, "", false) != "mad v0.1.0" {
		t.Fatal("问不到只留版本")
	}
	got := formatStartup("v0.1.0", false, "v0.2.0", true)
	if got != "mad v0.1.0\n有新版本 v0.2.0，更新：mad update" {
		t.Fatalf("启动行：%q", got)
	}
}

func TestInstallScriptsAndWorkflowNameAssets(t *testing.T) {
	ps := mustRead(t, "scripts/install.ps1")
	sh := mustRead(t, "scripts/install.sh")
	wf := mustRead(t, filepath.Join(".github", "workflows", "release.yml"))
	for _, name := range []string{"mad_windows_amd64.exe", "mad_darwin_amd64", "mad_darwin_arm64", "mad_linux_amd64", "checksums.txt"} {
		if !strings.Contains(wf, name) {
			t.Fatalf("workflow 缺少 %s", name)
		}
	}
	if !strings.Contains(ps, "mad_windows_amd64.exe") || !strings.Contains(ps, "Merge-MadUserPath") {
		t.Fatal("install.ps1 应声明 windows 资源名和 PATH 合并")
	}
	for _, name := range []string{"mad_linux_amd64", "mad_darwin_amd64", "mad_darwin_arm64", "mad_ensure_path", "releases/download"} {
		if !strings.Contains(sh, name) {
			t.Fatalf("install.sh 缺少 %s", name)
		}
	}
	if strings.Contains(sh, "https://api.github.com") || strings.Contains(ps, "https://api.github.com") {
		t.Fatal("安装脚本不应请求 api.github.com")
	}
	if !strings.Contains(ps, "releases/download") {
		t.Fatal("install.ps1 应直接下载 release 文件")
	}
}

func TestWindowsPathMergeOnce(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("PATH 合并在 PowerShell 里测")
	}
	cmd := exec.Command("powershell", "-NoProfile", "-Command", `
$env:MAD_INSTALL_SKIP='1'
. .\scripts\install.ps1
$dir = 'C:\Users\a\AppData\Local\mad'
$once = Merge-MadUserPath 'C:\Windows' $dir
$twice = Merge-MadUserPath $once $dir
if ($twice -ne $once) { Write-Error "duplicated"; exit 1 }
if ($once -notlike '*Local\mad') { Write-Error $once; exit 1 }
`)
	cmd.Dir = "."
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestUnixPathLineOnce(t *testing.T) {
	bash := workingBash(t)
	dir := t.TempDir()
	rc := filepath.Join(dir, "profile")
	script := filepath.Join(dir, "run.sh")
	body := "export MAD_INSTALL_SKIP=1\n. ./scripts/install.sh\n" +
		"mad_ensure_path \"$HOME/.local/bin\" \"$RC\" \"/usr/bin\"\n" +
		"mad_ensure_path \"$HOME/.local/bin\" \"$RC\" \"/usr/bin\"\n" +
		"count=$(grep -c '.local/bin' \"$RC\")\n" +
		"test \"$count\" -eq 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, script)
	cmd.Dir = "."
	cmd.Env = append(os.Environ(), "HOME="+dir, "RC="+rc)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func workingBash(t *testing.T) string {
	t.Helper()
	candidates := []string{}
	if p, err := exec.LookPath("bash"); err == nil {
		candidates = append(candidates, p)
	}
	candidates = append(candidates,
		`C:\Program Files\Git\bin\bash.exe`,
		`C:\Program Files\Git\usr\bin\bash.exe`,
	)
	for _, p := range candidates {
		out, err := exec.Command(p, "-c", "printf ok").Output()
		if err == nil && string(out) == "ok" {
			return p
		}
	}
	t.Skip("没有能执行脚本的 bash")
	return ""
}

func releaseServer(t *testing.T, tag, asset string, payload []byte, goodSum bool) *httptest.Server {
	t.Helper()
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])
	if !goodSum {
		hexSum = strings.Repeat("ab", 32)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + githubReleaseRepo + "/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tag_name":"` + tag + `","assets":[` +
				`{"name":"` + asset + `","browser_download_url":"` + srv.URL + `/asset"},` +
				`{"name":"checksums.txt","browser_download_url":"` + srv.URL + `/checksums.txt"}]}`))
		case "/asset":
			_, _ = w.Write(payload)
		case "/checksums.txt":
			_, _ = w.Write([]byte(hexSum + "  " + asset + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	return srv
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
