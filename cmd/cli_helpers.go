package cmd

import "context"

// cliCtx returns the cobra command context, or Background when the
// command is invoked directly (tests).
func cliCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
