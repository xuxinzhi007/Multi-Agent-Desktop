package approval

import "strings"

// subcommandTools 是带子命令的多段工具：记忆签名要取到第二个 token 才够细，
// 否则记住 `git status` 会把 `git push` 一并放过。
var subcommandTools = map[string]bool{
	"git":     true,
	"go":      true,
	"npm":     true,
	"npx":     true,
	"pnpm":    true,
	"yarn":    true,
	"cargo":   true,
	"docker":  true,
	"kubectl": true,
	"make":    true,
}

// bashConnectors 是不能作为命令首 token 的连接符 / 重定向符。
var bashConnectors = map[string]bool{
	"|": true, "||": true, "&&": true, "&": true, ";": true, ";;": true,
	">": true, ">>": true, "<": true, "<<": true, ">|": true, "(": true, ")": true,
}

// bashCombinators 会把命令切成可以单独记忆的段。重定向（>、>>、2>&1）属于同一段，不能切开。
var bashCombinators = map[string]bool{
	"|": true, "||": true, "&&": true, "&": true, ";": true, ";;": true,
}

// bashSignature 从一条 bash 命令里抽出「命令族签名」。规则确定性、可解释：
//   - 单段工具（ls / cat / rm 等）：签名 = 第一个 token；
//   - 多段工具（git / go / npm / npx / pnpm / yarn / cargo / docker / kubectl /
//     make）：签名 = 第一个 token + 第二个 token（子命令），例如 `go test`、
//     `git status`；同子命令带不同参数视为同签名（`git status` ≡ `git status --short`）。
//
// 解析不出时返回 ("", false)，调用方不入记忆、保守询问。退化情形：
// 命令为空、首 token 是管道 / 重定向 / 连接符、引号未闭合、多段工具缺子命令。
// 退化是有意的：拿不准命令族就别把记忆记宽，宁可贵一次点击，不放开一类命令。
func bashSignature(command string) (string, bool) {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return "", false
	}
	if unclosedQuote(cmd) {
		return "", false
	}
	tokens := shellTokens(cmd)
	if len(tokens) == 0 || bashConnectors[tokens[0]] {
		return "", false
	}
	base := tokens[0]
	if subcommandTools[base] {
		if len(tokens) < 2 {
			return "", false
		}
		return base + " " + tokens[1], true
	}
	return base, true
}

// unclosedQuote 报告字符串里单/双引号是否有未闭合的一侧。
func unclosedQuote(s string) bool {
	var single, double bool
	for _, r := range s {
		switch r {
		case '\'':
			single = !single
		case '"':
			double = !double
		}
	}
	return single || double
}

// shellTokens 按空白切分，保留单/双引号内的空白，并剥掉引号本身。
// 引号外的连接符（&&、;、| 等）即使贴在命令后面也会被拆成独立 token，
// 否则 `ls; git push` 会被当成一个叫 "ls;" 的命令。
func shellTokens(s string) []string {
	var tokens []string
	var cur strings.Builder
	inSingle, inDouble := false, false
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(s); {
		r := rune(s[i])
		if r >= 0x80 {
			cur.WriteByte(s[i])
			i++
			continue
		}
		switch {
		case s[i] == '\'' && !inDouble:
			inSingle = !inSingle
			i++
		case s[i] == '"' && !inSingle:
			inDouble = !inDouble
			i++
		case (s[i] == ' ' || s[i] == '\t' || s[i] == '\n') && !inSingle && !inDouble:
			flush()
			i++
		default:
			if !inSingle && !inDouble {
				if conn, n := connectorAt(s, i); n > 0 {
					flush()
					tokens = append(tokens, conn)
					i += n
					continue
				}
			}
			cur.WriteByte(s[i])
			i++
		}
	}
	flush()
	return tokens
}

func connectorAt(s string, i int) (string, int) {
	rest := s[i:]
	for _, c := range []string{"||", "&&", ";;", "|", ";", "&"} {
		if !strings.HasPrefix(rest, c) {
			continue
		}
		if c == "&" && i > 0 && (s[i-1] == '>' || s[i-1] == '<') {
			continue
		}
		return c, len(c)
	}
	return "", 0
}

// neverRememberSigs 是永远不能写入「本会话记住」清单的命令族。
// 即使用户勾了记住，下一次仍要问。git push 会改远端，不能靠一次点击放行后续所有推送。
var neverRememberSigs = map[string]bool{
	"git push": true,
}

func neverRemember(sig string) bool {
	return neverRememberSigs[strings.TrimSpace(sig)]
}

// bashSegments 按连接符 / 管道 / 重定向把一条命令切成独立段。
// 引号内的连接符不切开。空段丢掉。
func bashSegments(command string) []string {
	tokens := shellTokens(command)
	if len(tokens) == 0 {
		return nil
	}
	var segs []string
	var cur []string
	flush := func() {
		if len(cur) == 0 {
			return
		}
		segs = append(segs, strings.Join(cur, " "))
		cur = nil
	}
	for _, tok := range tokens {
		if bashCombinators[tok] {
			flush()
			continue
		}
		cur = append(cur, tok)
	}
	flush()
	return segs
}

// commandSignatures 抽出一条命令里每一段的命令族签名。
// 任何一段解析不出时 ok=false：整条命令不能靠记忆放行，也不该整条写入记忆。
func commandSignatures(command string) (sigs []string, ok bool) {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return nil, false
	}
	if unclosedQuote(cmd) {
		return nil, false
	}
	tokens := shellTokens(cmd)
	if len(tokens) == 0 || bashConnectors[tokens[0]] {
		return nil, false
	}
	segs := bashSegments(cmd)
	if len(segs) == 0 {
		return nil, false
	}
	for _, seg := range segs {
		sig, good := bashSignature(seg)
		if !good || sig == "" {
			return nil, false
		}
		sigs = append(sigs, sig)
	}
	return sigs, true
}

func containsNeverRemember(sigs []string) bool {
	for _, s := range sigs {
		if neverRemember(s) {
			return true
		}
	}
	return false
}

func rememberableSignatures(sigs []string) []string {
	var out []string
	for _, s := range sigs {
		if s != "" && !neverRemember(s) {
			out = append(out, s)
		}
	}
	return out
}
