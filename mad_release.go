package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// version 由发布构建注入：-ldflags "-X main.version=v0.1.0"。
// 本地 go run 保持 dev，不访问 GitHub。
var version = "dev"

const githubReleaseRepo = "xuxinzhi007/Multi-Agent-Desktop"

const (
	releaseDevSentence = "这是开发构建，不从 GitHub 更新"
	releaseBodyLimit   = 200 << 20
	releaseMetaLimit   = 2 << 20
)

func isReleaseVersion(v string) bool {
	v = strings.TrimSpace(v)
	return v != "" && v != "dev"
}

// releaseCommand 在唯一的位置参数是 version 或 update、且没有别的启动参数时返回该命令。
func (c cliArgs) releaseCommand() string {
	if c.Prompt != "" || c.Dir != "" || c.Resume || c.Model != "" || c.AgentID != "" || c.Executor || c.Help || c.Permission != "" || c.OutputFormat != "" {
		return ""
	}
	switch c.Task {
	case "version", "update":
		return c.Task
	default:
		return ""
	}
}

func parseSemver(s string) (maj, min, pat int, ok bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "v")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 1 || len(parts) > 3 || parts[0] == "" {
		return 0, 0, 0, false
	}
	nums := [3]int{}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return 0, 0, 0, false
		}
		nums[i] = n
	}
	return nums[0], nums[1], nums[2], true
}

func versionLess(current, latest string) bool {
	c1, c2, c3, ok1 := parseSemver(current)
	l1, l2, l3, ok2 := parseSemver(latest)
	if !ok1 || !ok2 {
		return false
	}
	if c1 != l1 {
		return c1 < l1
	}
	if c2 != l2 {
		return c2 < l2
	}
	return c3 < l3
}

func madAssetName(goos, goarch string) (string, error) {
	switch goos + "/" + goarch {
	case "windows/amd64":
		return "mad_windows_amd64.exe", nil
	case "darwin/amd64":
		return "mad_darwin_amd64", nil
	case "darwin/arm64":
		return "mad_darwin_arm64", nil
	case "linux/amd64":
		return "mad_linux_amd64", nil
	default:
		return "", fmt.Errorf("不支持这个系统：%s/%s", goos, goarch)
	}
}

func madInstallPath() (string, error) {
	if runtime.GOOS == "windows" {
		local := os.Getenv("LOCALAPPDATA")
		if local == "" {
			return "", fmt.Errorf("没有 LOCALAPPDATA")
		}
		return filepath.Join(local, "mad", "mad.exe"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "bin", "mad"), nil
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		aa, bb = a, b
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
	}
	return filepath.Clean(aa) == filepath.Clean(bb)
}

func checksumFor(checksums, name string) (string, bool) {
	for _, line := range strings.Split(checksums, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		n := strings.TrimPrefix(fields[len(fields)-1], "*")
		if n == name {
			return strings.ToLower(fields[0]), true
		}
	}
	return "", false
}

type ghAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

type ghRelease struct {
	Tag    string    `json:"tag_name"`
	Assets []ghAsset `json:"assets"`
}

func (r ghRelease) assetURL(name string) string {
	for _, a := range r.Assets {
		if a.Name == name {
			return a.URL
		}
	}
	return ""
}

type releaseClient struct {
	Base string
	Repo string
	HTTP *http.Client
}

func defaultReleaseClient(timeout time.Duration) releaseClient {
	return releaseClient{
		Base: "https://api.github.com",
		Repo: githubReleaseRepo,
		HTTP: &http.Client{Timeout: timeout},
	}
}

func (c releaseClient) latest(ctx context.Context) (ghRelease, error) {
	var rel ghRelease
	url := strings.TrimRight(c.Base, "/") + "/repos/" + c.Repo + "/releases/latest"
	body, err := c.get(ctx, url, releaseMetaLimit)
	if err != nil {
		return rel, err
	}
	if err := json.Unmarshal(body, &rel); err != nil {
		return rel, err
	}
	if strings.TrimSpace(rel.Tag) == "" {
		return rel, fmt.Errorf("release 没有 tag")
	}
	return rel, nil
}

func (c releaseClient) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	if c.HTTP == nil {
		return nil, fmt.Errorf("没有 HTTP 客户端")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mad/"+version)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("响应超过 %d 字节", limit)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return body, nil
}

type releaseOpts struct {
	Version     string
	GOOS        string
	GOARCH      string
	ExePath     string
	InstallPath string
	Client      releaseClient
	Out         io.Writer
	Err         io.Writer
}

func (o releaseOpts) installedHere() bool {
	return isReleaseVersion(o.Version) && samePath(o.ExePath, o.InstallPath)
}

func executeReleaseCommand(ctx context.Context, o releaseOpts, cmd string) int {
	if o.Out == nil {
		o.Out = io.Discard
	}
	if o.Err == nil {
		o.Err = io.Discard
	}
	switch cmd {
	case "version":
		fmt.Fprintln(o.Out, versionText(ctx, o))
		return 0
	case "update":
		msg, code := updateText(ctx, o)
		if code == 0 {
			fmt.Fprintln(o.Out, msg)
		} else {
			fmt.Fprintln(o.Err, msg)
		}
		return code
	default:
		fmt.Fprintln(o.Err, "未知命令")
		return 2
	}
}

func versionText(ctx context.Context, o releaseOpts) string {
	cur := strings.TrimSpace(o.Version)
	if cur == "" {
		cur = "dev"
	}
	if !isReleaseVersion(cur) {
		return "mad " + cur + "\n" + releaseDevSentence
	}
	rel, err := o.Client.latest(ctx)
	if err != nil || !versionLess(cur, rel.Tag) {
		return "mad " + cur
	}
	return "mad " + cur + "\n有新版本 " + rel.Tag + "，更新：mad update"
}

func updateText(ctx context.Context, o releaseOpts) (string, int) {
	cur := strings.TrimSpace(o.Version)
	if !o.installedHere() {
		return releaseDevSentence, 0
	}
	rel, err := o.Client.latest(ctx)
	if err != nil {
		return "暂时连不上 GitHub，没有更换。", 1
	}
	if !versionLess(cur, rel.Tag) {
		return "已经是最新的 " + cur, 0
	}
	name, err := madAssetName(o.GOOS, o.GOARCH)
	if err != nil {
		return err.Error() + "，没有更换。", 1
	}
	assetURL := rel.assetURL(name)
	sumURL := rel.assetURL("checksums.txt")
	if assetURL == "" || sumURL == "" {
		return "校验和不对，没有更换。", 1
	}
	sums, err := o.Client.get(ctx, sumURL, releaseMetaLimit)
	if err != nil {
		return "暂时连不上 GitHub，没有更换。", 1
	}
	data, err := o.Client.get(ctx, assetURL, releaseBodyLimit)
	if err != nil {
		return "暂时连不上 GitHub，没有更换。", 1
	}
	want, ok := checksumFor(string(sums), name)
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if !ok || got != want {
		return "校验和不对，没有更换。", 1
	}
	if err := replaceInstalledBinary(o.InstallPath, data); err != nil {
		return "没有换成新版本：" + err.Error(), 1
	}
	return "已更新到 " + rel.Tag + "，重新打开 mad", 0
}

func replaceInstalledBinary(dest string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := dest + ".new"
	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		return err
	}
	old := dest + ".old"
	_ = os.Remove(old)
	if _, err := os.Stat(dest); err == nil {
		if err := os.Rename(dest, old); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Rename(old, dest)
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func removeStaleBinary() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	old := exe + ".old"
	if samePath(exe, old) {
		return
	}
	_ = os.Remove(old)
}

func runReleaseCommand(cmd string) int {
	exe, _ := os.Executable()
	install, _ := madInstallPath()
	timeout := 2 * time.Second
	if cmd == "update" {
		timeout = 2 * time.Minute
	}
	return executeReleaseCommand(context.Background(), releaseOpts{
		Version:     version,
		GOOS:        runtime.GOOS,
		GOARCH:      runtime.GOARCH,
		ExePath:     exe,
		InstallPath: install,
		Client:      defaultReleaseClient(timeout),
		Out:         os.Stdout,
		Err:         os.Stderr,
	}, cmd)
}

// formatStartup 是启动时打到 stderr 的那一行。开发构建和一次性提问不查更新。
func formatStartup(ver string, oneShot bool, latest string, ok bool) string {
	if !isReleaseVersion(ver) {
		return ""
	}
	if oneShot || !ok || !versionLess(ver, latest) {
		return "mad " + ver
	}
	return "mad " + ver + "\n有新版本 " + latest + "，更新：mad update"
}

func writeStartupBanner(w io.Writer, args cliArgs) {
	if w == nil || !isReleaseVersion(version) {
		return
	}
	line := "mad " + version
	if !args.oneShot() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if rel, err := defaultReleaseClient(2 * time.Second).latest(ctx); err == nil {
			line = formatStartup(version, false, rel.Tag, true)
		}
	}
	fmt.Fprintln(w, line)
}
