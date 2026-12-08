package harness

import "github.com/GrayCodeAI/reflect/cmd"

// MountSessionRealm mounts private services for an agent session in the running
// Reflect invocation. Pass the session ID as the realm name and explicitly name
// any parent services it may import. Each service must declare Requires normally.
// Close the returned runtime when the session ends. The invocation also closes
// every remaining child in reverse mount order. Standalone hosts can call the
// identical MountRealm method on their own ServiceRuntime.
func MountSessionRealm(sessionID string, imports []string, specs ...ServiceSpec) (*ServiceRuntime, error) {
	return cmd.MountSessionRealm(sessionID, imports, specs...)
}
