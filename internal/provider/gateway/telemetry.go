package gateway

import (
	"os"
	"strings"

	relayengine "github.com/GrayCodeAI/relay-go/engine"
)

func adaptiveRoutingFromEnv() relayengine.AdaptiveRoutingConfig {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("REFLECT_ADAPTIVE_ROUTING"))) {
	case "1", "true", "yes", "on":
		return relayengine.AdaptiveRoutingConfig{Enabled: true}
	default:
		return relayengine.AdaptiveRoutingConfig{}
	}
}

// CacheTelemetry returns live prompt-cache hit-rate, TTFT, and estimated savings
// telemetry collected by the underlying Relay v1.2+ engine.
func (g *Gateway) CacheTelemetry() relayengine.CacheTelemetrySnapshot {
	if g == nil {
		return relayengine.CacheTelemetrySnapshot{}
	}
	if p, ok := g.Generator.(*engineProvider); ok && p != nil && p.eng != nil {
		return p.eng.CacheTelemetry()
	}
	return relayengine.CacheTelemetrySnapshot{}
}

// RouteTelemetry returns per-route adaptive EWMA latency/cost/error/cache stats
// when adaptive routing is enabled on the underlying Relay engine.
func (g *Gateway) RouteTelemetry() []relayengine.RouteTelemetryStats {
	if g == nil {
		return nil
	}
	if p, ok := g.Generator.(*engineProvider); ok && p != nil && p.eng != nil {
		return p.eng.RouteTelemetry()
	}
	return nil
}
