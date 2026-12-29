package gateway

import (
	"context"

	relayengine "github.com/GrayCodeAI/relay-go/engine"
)

// HostEnvironment holds non-secret host OS/architecture/CPU attributes gathered
// through Relay's engine facade.
type HostEnvironment struct {
	OSName        string
	OSVersion     string
	AppArch       string
	CPULogicalCnt int
}

// CollectHostEnvironment captures bounded non-secret host telemetry attributes
// from Relay's engine facade.
func CollectHostEnvironment(ctx context.Context) HostEnvironment {
	env := relayengine.CollectHostEnvironment(ctx)
	return HostEnvironment{
		OSName:        env.OSName,
		OSVersion:     env.OSVersion,
		AppArch:       env.AppArch,
		CPULogicalCnt: env.CPULogicalCnt,
	}
}

// NormalizeAPIKey validates and trims a user-supplied API key against HTTP-header
// ASCII safety rules without exposing secret material in error messages.
func NormalizeAPIKey(raw string) (value, rejectionReason string, ok bool) {
	return relayengine.NormalizeAPIKey(raw)
}
