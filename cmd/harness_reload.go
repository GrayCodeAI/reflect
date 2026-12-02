package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/harness/services"
)

func invocationServices() *services.Runtime {
	if c := nativeRegistry.Load(); c != nil {
		return c.runtime.Load()
	}
	return nil
}

// MountSessionRealm gives native plugins a session-owned child of this invocation.
func MountSessionRealm(sessionID string, imports []string, specs ...services.Spec) (*services.Runtime, error) {
	r := invocationServices()
	if r == nil {
		return nil, errors.New("no mounted harness invocation")
	}
	return r.MountRealm(sessionID, imports, specs...)
}

var serviceReloadMu sync.Mutex

func managePluginRealm(args []string) (string, error) {
	runtime := invocationServices()
	if len(args) == 1 && args[0] == "realms" {
		if runtime != nil {
			if names := runtime.RealmNames(); len(names) > 0 {
				return "Active harness realms\n  " + strings.Join(names, "\n  "), nil
			}
		}
		return "No harness realms are active.", nil
	}
	if len(args) != 2 || args[0] != "reload" {
		return "", fmt.Errorf("use /plugins reload ID or /plugins realms")
	}
	if runtime == nil {
		return "", fmt.Errorf("no harness services are active")
	}
	// Reload one row. Re-reading the profile also rechecks installed package
	// visibility, trust, config validation and dependency contracts.
	serviceReloadMu.Lock()
	defer serviceReloadMu.Unlock()
	next, err := composeHarness(installedHarnessBundle, false)
	if err != nil {
		return "", err
	}
	return replaceMountedService(nil, runtime, args[1], next)
}

// The caller holds serviceReloadMu across validation, replacement and plan publication.
func replaceMountedService(watchContext context.Context, runtime *services.Runtime, id string, next harnessBoot) (string, error) {
	old := mountedHarness.Load()
	if old == nil || !runtime.Active(id) {
		return "", fmt.Errorf("harness service %q is inactive or unknown", id)
	}
	merged, err := old.WithServiceFrom(id, next.plan)
	if err != nil {
		return "", err
	}
	for _, spec := range next.services {
		if spec.ID == id {
			for _, dep := range spec.Requires {
				if old.Choice(dep) != next.plan.Choice(dep) || !sameProfileConfig(old.Config(dep), next.plan.Config(dep)) {
					return "", fmt.Errorf("service %q requires %q, whose profile binding changed. Restart the invocation to apply both bindings", id, dep)
				}
			}
			if watchContext != nil {
				spec.Start = watchedFactory(watchContext, spec.Start)
			}
			if err := runtime.Replace(spec); err != nil {
				return "", fmt.Errorf("reload %q: %w", id, err)
			}
			mountedHarness.Store(&merged)
			return fmt.Sprintf("Reloaded %s (%s).", id, merged.Choice(id)), nil
		}
	}
	return "", fmt.Errorf("profile has no service factory for %q", id)
}
