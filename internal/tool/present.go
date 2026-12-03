package tool

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// PresentKind 决定超长结果怎么放进上下文。
type PresentKind int

const (
	// PresentPlain 不是扫描也不是日志。放不下时只留前缀，并按统一页脚说明。
	PresentPlain PresentKind = iota
	// PresentSpan 是连续行（read_file、restore_observation）。只留前缀。
	PresentSpan
	// PresentList 是一行一条的命中清单。只留前缀，游标按条数前进。
	PresentList
	// PresentLog 是命令和子任务回传。结论在末尾，只留末尾。
	PresentLog
)

// Presenter 由工具声明自己的展示方式。没声明的按 PresentPlain。
type Presenter interface {
	Present() PresentKind
}

// CacheClass 决定同参数的下一次调用是复用、重跑，还是按工作区指纹区分。
type CacheClass int

const (
	// CacheReuse 参数相同就复用上一次结果。
	CacheReuse CacheClass = iota
	// CacheStamp 参数相同且工作区指纹没变才复用（verify）。
	CacheStamp
	// CacheRerun 每次都重新执行（bash）。连续第三次拒绝。
	CacheRerun
	// CacheScan 按「参数 + 游标 + 工作区指纹」复用一页，并记住还没走完的游标。
	CacheScan
)

// CacheClassifier 由工具声明缓存方式。没声明的按 CacheReuse。
type CacheClassifier interface {
	CacheClass() CacheClass
}

// Coverage 是这一次调用扫到了哪里。注册表用它拼唯一的页脚。
type Coverage struct {
	Active   bool
	Scope    string
	Covered  string
	Complete bool
	Cursor   string
	// Skip 是这一页之前已经跳过的条数或行下标。
	Skip int
	// Total 是扫完时的总条数。0 表示不知道。
	Total   int
	AtLeast bool
	Rescan  bool
	// Span 为真时，裁切按行区间而不是按命中条数改写覆盖说明。
	Span bool
	// PathCursor 为真时，清单的游标是最后一条路径，不是条数。
	PathCursor bool
	// Continue 非空时，未完成的「继续」行用这句话，不再写 cursor。
	// 用于截断之后带 cursor 也补不回来的情况，例如每个文件只列了前若干个声明。
	Continue string
}

const footerRoom = 480

func cacheClassOf(t Tool) CacheClass {
	if c, ok := t.(CacheClassifier); ok {
		return c.CacheClass()
	}
	return CacheReuse
}

func presentKindOf(t Tool) PresentKind {
	if p, ok := t.(Presenter); ok {
		return p.Present()
	}
	return PresentPlain
}

// scopeKey 是去掉游标之后的调用范围，用来记住「这一页还没走完」。
func scopeKey(c Call) string {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(c.Input, &m); err != nil {
		return c.Name + ":" + fingerprint(c)
	}
	delete(m, "cursor")
	delete(m, "offset")
	raw, err := json.Marshal(m)
	if err != nil {
		return c.Name + ":" + fingerprint(c)
	}
	h := sha256Sum(raw)
	return c.Name + ":" + h
}

func argCursor(in json.RawMessage) string {
	var m map[string]any
	if err := json.Unmarshal(in, &m); err != nil {
		return ""
	}
	if s := scalarCursor(m["cursor"]); s != "" && s != "0" {
		return s
	}
	if s := scalarCursor(m["offset"]); s != "" && s != "0" {
		return s
	}
	return ""
}

func scalarCursor(v any) string {
	switch n := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(n)
	case float64:
		if n <= 0 {
			return ""
		}
		return strconv.Itoa(int(n))
	default:
		s := strings.TrimSpace(fmt.Sprint(v))
		if s == "" || s == "0" || s == "<nil>" {
			return ""
		}
		return s
	}
}

func sha256Sum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// present 把工具的逻辑结果收成模型能看的一页。扫描类的页脚只在这里拼。
func (r *Registry) present(t Tool, res Result) Result {
	if res.Status == StatusError || res.Status == StatusDenied || res.Status == StatusCanceled || res.Status == StatusTimeout {
		res.Meta.BytesRaw = len(res.Content)
		res.Meta.BytesSent = len(res.Content)
		return res
	}
	kind := presentKindOf(t)
	limit := r.MaxResultBytes
	if limit <= 0 {
		limit = ContentPageBytes
	}
	res.Meta.BytesRaw = len(res.Content)
	switch kind {
	case PresentLog:
		if len(res.Content) <= limit {
			res.Meta.BytesSent = len(res.Content)
			return res
		}
		saved := r.saveObservation(res)
		res = clipLogTail(res, limit, saved)
	case PresentSpan, PresentList:
		if !res.Coverage.Active {
			res.Coverage.Active = true
			res.Coverage.Complete = true
			res.Coverage.Scope = t.Name()
		}
		res.Coverage.Span = kind == PresentSpan
		res = fitScan(res, limit)
		res = composeScan(res)
	default:
		if len(res.Content) <= limit {
			res.Meta.BytesSent = len(res.Content)
			return res
		}
		saved := r.saveObservation(res)
		res = clipPlain(res, limit, saved)
	}
	res.Meta.BytesSent = len(res.Content)
	return res
}

func fitScan(res Result, limit int) Result {
	budget := limit - footerRoom
	if budget < 64 {
		budget = limit
	}
	if len(res.Content) <= budget {
		return res
	}
	before := countKeptLines(res.Content)
	fitted, n := fitPrefixLines(res.Content, budget)
	res.Content = fitted
	res.Coverage.Complete = false
	if res.Coverage.Span {
		if cur, err := strconv.Atoi(res.Coverage.Cursor); err == nil && before >= n {
			res.Coverage.Cursor = strconv.Itoa(cur - (before - n))
		} else {
			res.Coverage.Cursor = strconv.Itoa(res.Coverage.Skip + n)
		}
		res.Coverage.Covered = fmt.Sprintf("从第 %d 行起的连续 %d 行", res.Coverage.Skip+1, n)
		return res
	}
	if res.Coverage.PathCursor {
		res.Coverage.Cursor = lastLine(fitted)
		res.Coverage.Covered = fmt.Sprintf("本页列出 %d 条，下一次跳过小于等于该路径的条目", n)
		return res
	}
	res.Coverage.Cursor = strconv.Itoa(res.Coverage.Skip + n)
	if res.Coverage.Total > 0 && !res.Coverage.AtLeast {
		res.Coverage.Covered = fmt.Sprintf("命中 %d 条，本页列出 %d 条", res.Coverage.Total, n)
	} else {
		res.Coverage.Covered = fmt.Sprintf("本页列出 %d 条", n)
		if res.Coverage.AtLeast {
			res.Coverage.Covered += "，扫描至少 5000 条"
		}
	}
	return res
}

func fitPrefixLines(content string, budget int) (string, int) {
	if len(content) <= budget {
		return content, countKeptLines(content)
	}
	cut := clipPrefixBytes(content, budget)
	if i := strings.LastIndex(cut, "\n"); i > 0 {
		cut = cut[:i+1]
	}
	return cut, countKeptLines(cut)
}

func lastLine(s string) string {
	s = strings.TrimRight(s, "\n")
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		return s[i+1:]
	}
	return s
}

func countKeptLines(s string) int {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

func composeScan(res Result) Result {
	if !res.Coverage.Active {
		return res
	}
	cov := res.Coverage
	if cov.Scope == "" {
		cov.Scope = "本次调用"
	}
	if cov.Covered == "" {
		if cov.Complete {
			cov.Covered = "已全部返回"
		} else {
			cov.Covered = "未扫完"
		}
	}
	if cov.Rescan {
		cov.Covered += fmt.Sprintf("。按当前工作区重扫，跳过前 %d 条", cov.Skip)
	}
	word := "是"
	if !cov.Complete {
		word = "否"
	}
	var b strings.Builder
	if res.Content != "" && !strings.HasSuffix(res.Content, "\n") {
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "范围：%s\n覆盖：%s\n完整：%s\n", cov.Scope, cov.Covered, word)
	if !cov.Complete {
		if cov.Continue != "" {
			fmt.Fprintf(&b, "继续：%s\n", cov.Continue)
		} else {
			fmt.Fprintf(&b, "继续：同一工具，cursor=%s\n", cov.Cursor)
		}
	}
	res.Content += b.String()
	if cov.Complete {
		if res.Status == "" || res.Status == StatusTruncated {
			res.Status = StatusOK
		}
		res.Meta.Truncated = false
	} else {
		res.Status = StatusTruncated
		res.Meta.Truncated = true
	}
	res.Coverage = cov
	return res
}

// Compose 给直接调用 Execute 的测试补上和生产环境相同的页脚。
func Compose(res Result) Result {
	if !res.Coverage.Active {
		return res
	}
	return composeScan(res)
}

func clipLogTail(res Result, limit int, saved bool) Result {
	raw := len(res.Content)
	var note string
	if saved {
		note = fmt.Sprintf("\n原文 %s，这次只附上末尾，中间没有放进上下文。更早的部分用 restore_observation(call_id=%q, offset=0)。\n", HumanBytes(raw), res.CallID)
	} else {
		note = fmt.Sprintf("\n原文 %s，这次只附上末尾，中间没有放进上下文。这次没有留存原文。\n", HumanBytes(raw))
	}
	budget := limit - len(note)
	if budget < 1 {
		budget = 1
	}
	res.Content = clipSuffixBytes(res.Content, budget) + note
	res.Status = StatusTruncated
	res.Meta.Truncated = true
	res.Meta.BytesSent = len(res.Content)
	return res
}

func clipPlain(res Result, limit int, saved bool) Result {
	note := "\n范围：本次输出\n覆盖：只保留了开头\n完整：否\n继续：缩小范围后重试\n"
	if saved {
		note = fmt.Sprintf("\n范围：本次输出\n覆盖：只保留了开头\n完整：否\n继续：restore_observation(call_id=%q, offset=0)\n", res.CallID)
	}
	budget := limit - len(note)
	if budget < 1 {
		budget = limit
	}
	chunk := clipPrefixBytes(res.Content, budget)
	if i := strings.LastIndex(chunk, "\n"); i > 0 {
		chunk = chunk[:i+1]
	}
	res.Content = chunk + note
	res.Status = StatusTruncated
	res.Meta.Truncated = true
	res.Meta.BytesSent = len(res.Content)
	return res
}
