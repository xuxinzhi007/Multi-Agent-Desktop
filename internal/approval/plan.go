package approval

import "strings"

// readOnlyCommands 是计划模式下允许直接执行的「看起来只读」的命令族。
// 不在表里的一律视为会改环境，直接拒绝。宁可比实际更严，不把写操作放出去。
var readOnlyCommands = map[string]bool{
	"ls": true, "dir": true, "pwd": true, "cat": true, "head": true, "tail": true,
	"more": true, "less": true, "file": true, "stat": true, "wc": true,
	"which": true, "where": true, "whereis": true, "type": true, "echo": true,
	"printf": true, "true": true, "false": true, "date": true, "whoami": true,
	"id": true, "uname": true, "hostname": true, "env": true, "printenv": true,
	"basename": true, "dirname": true, "realpath": true, "readlink": true,
	"find": true, "grep": true, "egrep": true, "fgrep": true, "rg": true,
	"ag": true, "ack": true, "tree": true, "bat": true, "hexdump": true,
	"xxd": true, "md5sum": true, "sha256sum": true, "sha1sum": true,
	"diff": true, "cmp": true, "comm": true, "sort": true, "uniq": true,
	"cut": true, "tr": true,
	"get-childitem": true, "get-content": true, "get-location": true,
	"get-command": true, "get-process": true, "get-date": true,
	"write-output": true, "write-host": true, "select-object": true,
	"format-table": true, "format-list": true, "out-string": true,
	"measure-object": true, "select-string": true,
}

// readOnlySubcommands 是多段工具里明确只读的子命令。
var readOnlySubcommands = map[string]map[string]bool{
	"git": {
		"status": true, "log": true, "show": true, "diff": true, "blame": true,
		"ls-files": true, "ls-tree": true, "rev-parse": true, "describe": true,
		"cat-file": true, "version": true, "help": true, "grep": true,
		"shortlog": true, "name-rev": true, "rev-list": true,
	},
	"go":      {"list": true, "env": true, "version": true, "doc": true, "help": true},
	"npm":     {"ls": true, "list": true, "view": true, "outdated": true, "help": true},
	"npx":     {"--help": true, "help": true},
	"pnpm":    {"ls": true, "list": true, "view": true, "outdated": true, "help": true},
	"yarn":    {"list": true, "info": true, "help": true},
	"cargo":   {"help": true, "version": true, "tree": true, "metadata": true},
	"docker":  {"ps": true, "images": true, "inspect": true, "logs": true, "version": true, "help": true},
	"kubectl": {"get": true, "describe": true, "logs": true, "explain": true, "api-resources": true, "version": true, "help": true},
	"make":    {"-n": true, "--dry-run": true, "help": true},
}

// writeRedirects 把输出写到文件，即使左边是 echo 也算改环境。
var writeRedirects = map[string]bool{
	">": true, ">>": true, ">|": true,
}

// CommandMutating 判断一条命令（可能带 && / ; / |）会不会改文件或环境。
// 解析不出、任一段不在只读表、或带写重定向时返回 true。计划模式据此拒绝。
func CommandMutating(command string) bool {
	cmd := strings.TrimSpace(command)
	if cmd == "" || unclosedQuote(cmd) {
		return true
	}
	tokens := shellTokens(cmd)
	if len(tokens) == 0 || bashConnectors[tokens[0]] {
		return true
	}
	if hasWriteRedirect(tokens) {
		return true
	}
	sigs, ok := commandSignatures(cmd)
	if !ok || len(sigs) == 0 {
		return true
	}
	for _, sig := range sigs {
		if mutatingSignature(sig) {
			return true
		}
	}
	return false
}

func mutatingSignature(sig string) bool {
	sig = strings.ToLower(strings.TrimSpace(sig))
	if sig == "" {
		return true
	}
	base, sub, found := strings.Cut(sig, " ")
	if found {
		if allowed := readOnlySubcommands[base]; allowed != nil && allowed[sub] {
			return false
		}
		return true
	}
	return !readOnlyCommands[sig]
}

func planBlocked(callName, command string) bool {
	if callName == "bash" {
		return CommandMutating(command)
	}
	// 计划模式拦下所有写工具：读文件、搜索不会走进审批。
	return true
}

func hasWriteRedirect(tokens []string) bool {
	for _, tok := range tokens {
		if writeRedirects[tok] {
			return true
		}
		if isFDRedirect(tok) {
			continue
		}
		if strings.Contains(tok, ">") {
			return true
		}
	}
	return false
}

// isFDRedirect 是把一个已打开的描述符接到另一个，例如 2>&1，并不写文件。
func isFDRedirect(tok string) bool {
	switch tok {
	case "2>&1", "1>&2", ">&2", "2>&2", "1>&1", ">&1":
		return true
	}
	return false
}
