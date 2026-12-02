package hooks

import "context"

// RunAsync schedules work on the registry for this session. WaitAsync can
// drain pending plugin observers even after the triggering request ends.
func RunAsync(ctx context.Context, fn func(context.Context)) {
	if ctx == nil {
		ctx = context.Background()
	}
	r := registryFor(ctx)
	r.asyncWG.Add(1)
	go func() {
		defer r.asyncWG.Done()
		fn(context.WithoutCancel(ctx))
	}()
}
