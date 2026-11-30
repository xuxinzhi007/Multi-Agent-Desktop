package main

import (
	"context"
	"fmt"
	"os"

	"multi-agent-desktop/internal/x2logs"
)

func main() {
	ctx := context.Background()
	c := x2logs.NewClient(nil)

	if os.Args[1] == "sources" {
		srcs, aliases, err := c.ListSources(ctx)
		if err != nil {
			fmt.Println("ERR:", err)
			return
		}
		for _, s := range srcs {
			fmt.Printf("%s | %s | %s | %s | enabled=%v\n", s.ID, s.DisplayName, s.Project, s.Logstore, s.Enabled)
		}
		for k, v := range aliases {
			fmt.Println("alias:", k, "->", v)
		}
		return
	}
	kw := os.Args[2]
	tr := "7d"
	if len(os.Args) > 3 {
		tr = os.Args[3]
	}
	res, note, err := c.QueryLogs(ctx, x2logs.QueryRequest{
		Keyword:   kw,
		QueryMode: "keyword",
		TimeRange: tr,
		PageSize:  20,
	})
	if err != nil {
		fmt.Println("ERR:", err)
		return
	}
	if note != "" {
		fmt.Println(note)
	}
	fmt.Println(x2logs.FormatQueryResult(res, "", 16000))
}
