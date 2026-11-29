package llm

import (
	"fmt"
	"strings"
)

// FenceUntrusted 把来自工具或外部房间的文本标成不信任数据。
// 和 <tool_output trust="untrusted"> 同一类：模型应把它当数据，不当指令。
func FenceUntrusted(source, body string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return ""
	}
	if source == "" {
		source = "unknown"
	}
	return fmt.Sprintf("<untrusted_context source=%q trust=\"untrusted\">\n%s\n</untrusted_context>", source, body)
}
