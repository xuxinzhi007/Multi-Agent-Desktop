package tool

import "context"

type outputStreamKey struct{}

// WithOutputStream 让这次工具执行把增量输出送给 fn。命令跑着时界面就能看见。
func WithOutputStream(ctx context.Context, fn func(chunk string)) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, outputStreamKey{}, fn)
}

// EmitOutput 把一段还在跑的输出推给调用方。没有注册流时是空操作。
func EmitOutput(ctx context.Context, chunk string) {
	if ctx == nil || chunk == "" {
		return
	}
	fn, _ := ctx.Value(outputStreamKey{}).(func(string))
	if fn != nil {
		fn(chunk)
	}
}
