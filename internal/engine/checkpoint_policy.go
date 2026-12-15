package engine

import (
	"context"
	"fmt"
)

// checkpointPersistence enforces DeepSeek-Harness session-checkpoint-policy
// fail-closed durability before side-effecting model streams or top-level tool
// execution.
func checkpointPersistence(ctx context.Context, persist *PersistenceService) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("aborted before dispatch: %w", err)
		}
	}
	if persist != nil {
		if err := persist.FlushWriteBehind(); err != nil {
			return fmt.Errorf("session checkpoint failed: %w", err)
		}
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("aborted after checkpoint before dispatch: %w", err)
		}
	}
	return nil
}
