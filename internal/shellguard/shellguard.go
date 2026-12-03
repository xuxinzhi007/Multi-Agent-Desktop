// Package shellguard 在命令执行前挡掉明显会毁掉机器的写法。
//
// 这不是沙箱，也不可能覆盖所有变体。目标只有三个：
//   - 整盘/根目录/系统目录/家目录的删除与覆盖
//   - 关机、重启、清盘
//   - fork bomb
//
// 判定方式分两层：
//  1. 正则黑名单（直接认字面量）
//  2. 目标解析：把 $HOME、${HOME}、~ 这类写法展开成真实绝对路径，
//     再看这个路径是不是「根/系统目录/家目录本身」。第 2 层解决的是
//     `rm -rf $HOME`、`find ~ -delete` 这类黑名单永远追不完的变体。
//
// 误杀正常开发命令（rm -rf node_modules、git clean）比漏杀更糟，
// 所以只拦「目标是敏感目录本身」，相对路径与目录内的具体子目录一律放行。
package shellguard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var rules = []struct {
	re     *regexp.Regexp
	reason string
}{
	{
		// 目标必须是「根/家目录/系统目录本身」才算。
		// `~/` 后面接具体子目录（~/Documents/proj）是正常工作区，不能拦。
		re:     regexp.MustCompile(`(?i)\brm\s+-[a-z]*(?:r[a-z]*f|f[a-z]*r)[a-z]*\s+(?:/|/\*|~|~/\*|~/|/etc|/usr|/var|/home|/System|/Library)(?:\s|$|/\*)`),
		reason: "拒绝删除根目录、家目录或系统目录",
	},
	{
		re:     regexp.MustCompile(`(?i)\b(format-volume|clear-disk|initialize-disk|diskpart|mkfs(\.\w+)?)\b`),
		reason: "拒绝格式化或清空磁盘",
	},
	{
		// Windows 的 format 后面跟盘符才是真的在格式化；`dotnet format` 之类不匹配。
		re:     regexp.MustCompile(`(?i)\bformat\s+([a-z]:(\s|$)|/fs:)`),
		reason: "拒绝格式化磁盘",
	},
	{
		re:     regexp.MustCompile(`(?i)\bdd\s+.*of=/dev/(sd|nvme|hd|disk)`),
		reason: "拒绝直接写块设备",
	},
	{
		re:     regexp.MustCompile(`(?i)\b(shutdown|restart-computer|stop-computer)\b`),
		reason: "拒绝关机或重启",
	},
	{
		re:     regexp.MustCompile(`(?i):\s*\(\s*\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`),
		reason: "拒绝 fork bomb",
	},
}

// Check 返回是否拦截以及原因。
func Check(command string) (bool, string) {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return false, ""
	}
	// 去掉多余空白，避免用换行/多空格绕过简单规则。
	cmd = strings.Join(strings.Fields(cmd), " ")
	for _, r := range rules {
		if r.re.MatchString(cmd) {
			return true, r.reason
		}
	}
	if blocked, reason := checkWindowsDeleteRoot(cmd); blocked {
		return true, reason
	}
	return checkTargets(cmd)
}

// checkWindowsDeleteRoot 只看删除命令自己的参数。
// 目标是盘符根、文件系统根或家目录本身才拒绝。
// 同一行后面的 cd ../../.. 不再被当成「在删根目录」。
func checkWindowsDeleteRoot(cmd string) (bool, string) {
	for _, sub := range splitCommands(cmd) {
		fields := strings.Fields(sub)
		if len(fields) == 0 {
			continue
		}
		switch strings.ToLower(fields[0]) {
		case "remove-item", "del", "erase", "rmdir":
		default:
			continue
		}
		for _, f := range fields[1:] {
			low := strings.ToLower(strings.Trim(f, `"'`))
			if windowsDeleteFlag(low) {
				continue
			}
			if dangerousDeleteTarget(low) {
				return true, "拒绝删除盘符根、系统目录或家目录"
			}
		}
	}
	return false, ""
}

func windowsDeleteFlag(low string) bool {
	switch low {
	case "/s", "/q", "/f", "/a", "/p":
		return true
	}
	return strings.HasPrefix(low, "-")
}

func dangerousDeleteTarget(low string) bool {
	switch low {
	case "/", "/*", "\\", "~", "~/", "~/*", "~\\", "~\\*":
		return true
	}
	if strings.HasPrefix(low, "%systemroot%") || strings.HasPrefix(low, "%windir%") {
		return true
	}
	if len(low) >= 2 && low[1] == ':' {
		rest := strings.Trim(low[2:], `/\*`)
		if rest == "" {
			return true
		}
	}
	return false
}

// sensitivePaths 是「删了就回不来」的目录。比对的是目录本身，不是它下面的子目录。
var sensitivePaths = buildSensitive()

func buildSensitive() map[string]string {
	out := map[string]string{
		"/": "根目录", "/etc": "系统目录", "/usr": "系统目录", "/var": "系统目录",
		"/bin": "系统目录", "/sbin": "系统目录", "/boot": "系统目录", "/lib": "系统目录",
		"/System": "系统目录", "/Library": "系统目录", "/Applications": "系统目录",
		"/private": "系统目录", "/Users": "用户目录根", "/home": "用户目录根",
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && home != "/" {
		// 家目录本身算敏感：删掉它就是丢掉自己的所有文件。
		// ~/Documents 这类子目录不算 —— 那是正常的开发操作。
		out[filepath.Clean(home)] = "家目录"
	}
	return out
}

// varPattern 匹配命令里的 shell 变量与家目录缩写。
var varPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// targetPattern 抓「删除、移动、拷盖、改权限」这类命令的目标参数。
// 只取命令词后面第一个看起来像路径的参数，够用且不误杀。
var targetPattern = regexp.MustCompile(`(?i)\b(rm|rmdir|mv|chmod|chown|truncate|shred|srm|find)\b([^|;&]*)$`)

// splitCommands 把一行拆成多条命令，避免只看第一条。
func splitCommands(cmd string) []string {
	parts := strings.FieldsFunc(cmd, func(r rune) bool {
		return r == ';' || r == '&' || r == '|' || r == '\n'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// expandTarget 把 $HOME、${HOME}、$USER、~ 展开成可比较的绝对路径。
// 展开不了就原样返回，后面的绝对路径判定会跳过它。
func expandTarget(s string) string {
	home, _ := os.UserHomeDir()
	switch {
	case s == "~" || s == "~/":
		if home != "" {
			return home
		}
	case strings.HasPrefix(s, "~/"):
		if home != "" {
			return filepath.Join(home, s[2:])
		}
	}
	return varPattern.ReplaceAllStringFunc(s, func(m string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(m, "${"), "$"), "}")
		if name == "HOME" && home != "" {
			return home
		}
		if v, ok := os.LookupEnv(name); ok && v != "" {
			return v
		}
		return m
	})
}

// checkTargets 检查每条子命令的路径目标是否落在敏感目录本身。
func checkTargets(cmd string) (bool, string) {
	for _, sub := range splitCommands(cmd) {
		m := targetPattern.FindStringSubmatch(sub)
		if m == nil {
			continue
		}
		// 只看命令词后面的参数，命令词本身不参与判定。
		for _, field := range strings.Fields(m[2]) {
			if strings.HasPrefix(field, "-") {
				continue
			}
			target := expandTarget(strings.Trim(field, `"'`))
			if target == "/" || target == "/*" {
				return true, "拒绝操作根目录（/），这是不可恢复的"
			}
			if !filepath.IsAbs(target) {
				// 相对路径不可能是根或家目录本身，放开。
				continue
			}
			clean := filepath.Clean(target)
			if why, ok := sensitivePaths[clean]; ok {
				return true, "拒绝操作" + why + "（" + clean + "），这是不可恢复的"
			}
		}
	}
	return false, ""
}

// readOnlyCommands 是不改环境的命令。命中它们的命令在无交互终端时直接放行，
// 不必等一张永远不会有人点的审批卡。
//
// 为什么需要这份清单：`-p`（脚本模式）没有终端，审批一律按拒绝。没有白名单时
// 一句 `find . -name '*.go'` 都会撞审批墙被拒，模型只能降级成逐文件 read_file，
// 用户白付 token 和时延；更糟的是模型改用 bash heredoc 写文件，同样被拒，
// 调研成果直接丢。
//
// 判定刻意保守：只认「命令字在开头、且没有任何写/串联符号」的简单形式。
// 带 > >> | && ; $( ` 等的命令一律不算只读——管道本身可能藏写操作。
var readOnlyCommands = map[string]bool{
	"ls": true, "cat": true, "head": true, "tail": true, "wc": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true,
	"find": true, "fd": true, "tree": true,
	"pwd": true, "whoami": true, "id": true, "uname": true, "date": true,
	"echo": true, "which": true, "type": true, "file": true, "stat": true,
	"du": true, "df": true, "sed -n": true,
	"git status": true, "git log": true, "git diff": true, "git show": true,
	"git branch": true, "git remote": true, "git blame": true, "git ls-files": true,
	"go env": true, "go version": true, "go list": true, "go doc": true,
	"node --version": true, "npm --version": true, "python --version": true,
}

// shellRewriteTokens 一旦出现，命令就可能写文件或串联别的命令，不再算只读。
var shellRewriteTokens = []string{
	">", ">>", "|", "&&", "||", ";", "$(", "`", "&>", "<<",
	" rm ", " mv ", " cp ", " tee ", " dd ", " chmod ", " chown ",
	" -delete", " -exec", " xargs ",
}

// IsReadOnlyQuery 判断这条命令能不能跟别的读一起跑。
// 只读白名单里的命令可以。另外只放行不写文件、不提交正文的 curl：
// 查状态、对结果这种 GET。带 -d / -X POST / 上传 / 落盘的仍然独占。
func IsReadOnlyQuery(command string) bool {
	segs := splitAndOr(command)
	if len(segs) == 0 {
		return false
	}
	for _, seg := range segs {
		if isSingleReadOnly(seg) || isCurlRead(seg) {
			continue
		}
		return false
	}
	return true
}

func isCurlRead(command string) bool {
	flat := strings.Join(strings.Fields(command), " ")
	if flat != "curl" && !strings.HasPrefix(flat, "curl ") {
		return false
	}
	for _, tok := range shellRewriteTokens {
		if strings.Contains(flat, tok) {
			return false
		}
	}
	for _, bad := range []string{" -d", " --data", " -F", " --form", " -T", " --upload-file", " -o", " --output"} {
		if strings.Contains(flat, bad) {
			return false
		}
	}
	lower := strings.ToLower(flat)
	for _, bad := range []string{
		"-xpost", "-xput", "-xpatch", "-xdelete",
		"-x post", "-x put", "-x patch", "-x delete",
		"--request post", "--request put", "--request patch", "--request delete",
	} {
		if strings.Contains(lower, bad) {
			return false
		}
	}
	return true
}

// IsReadOnly 判断一条命令是否只读。
//
// 判定顺序：先确认没有写/串联符号，再看命令前缀是否落在白名单里。
// 白名单按前缀匹配（"git status --short" 命中 "git status"），
// 但要求前缀之后是结尾或空白，避免 "lsblk" 被 "ls" 放行。
func IsReadOnly(command string) bool {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return false
	}
	// && 和 ; 是「依次执行」：逐段判定，全段只读才算只读。
	// 长任务里模型天然爱写 `ls && git status`，整条否定会白拒掉一半的无害命令。
	//
	// 管道与重定向不逐段拆：| 后面的命令可能吃前面输出做写入，
	// `cat a | tee b` 拆开看每段都不像写，合起来却是写文件。
	for _, seg := range splitAndOr(cmd) {
		if !isSingleReadOnly(seg) {
			return false
		}
	}
	return true
}

// splitAndOr 只按 && 与 ; 拆段，不碰管道。
func splitAndOr(cmd string) []string {
	parts := strings.Split(strings.ReplaceAll(cmd, "\n", " ; "), ";")
	var out []string
	for _, p := range parts {
		for _, q := range strings.Split(p, "&&") {
			if t := strings.TrimSpace(q); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

// isSingleReadOnly 判定一段不带串联符号的命令。
func isSingleReadOnly(command string) bool {
	flat := strings.Join(strings.Fields(command), " ")
	if flat == "" {
		return false
	}
	for _, tok := range shellRewriteTokens {
		if strings.Contains(flat, tok) {
			return false
		}
	}
	for prefix := range readOnlyCommands {
		if flat == prefix || strings.HasPrefix(flat, prefix+" ") {
			return true
		}
	}
	return false
}
