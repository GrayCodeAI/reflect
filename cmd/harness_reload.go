package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	cascade := len(args) == 3 && args[2] == "--cascade"
	if (len(args) != 2 && !cascade) || args[0] != "reload" {
		return "", fmt.Errorf("use /plugins reload ID [--cascade] or /plugins realms")
	}
	if runtime == nil {
		return "", fmt.Errorf("no harness services are active")
	}
	// Re-reading the profile also rechecks installed package
	// visibility, trust, config validation and dependency contracts.
	serviceReloadMu.Lock()
	defer serviceReloadMu.Unlock()
	next, err := composeHarness(installedHarnessBundle, false)
	if err != nil {
		return "", err
	}
	if cascade {
		plan := mountedHarness.Load()
		if plan == nil {
			return "", errors.New("no mounted harness profile")
		}
		group, err := serviceCascade(runtime, plan.Rows(), args[1], "reload")
		if err != nil {
			return "", err
		}
		return replaceMountedGroup(nil, runtime, group, next)
	}
	return replaceMountedService(nil, runtime, args[1], next)
}

// The caller holds serviceReloadMu across validation, replacement and plan publication.
func replaceMountedService(watchContext context.Context, runtime *services.Runtime, id string, next harnessBoot) (string, error) {
	return replaceMountedGroup(watchContext, runtime, []string{id}, next)
}

func replaceMountedGroup(watchContext context.Context, runtime *services.Runtime, ids []string, next harnessBoot) (string, error) {
	old := mountedHarness.Load()
	if old == nil {
		return "", errors.New("no mounted harness profile")
	}
	merged := *old
	var specs []services.Spec
	for _, id := range ids {
		if !runtime.Active(id) {
			return "", fmt.Errorf("harness service %q is inactive or unknown", id)
		}
		var err error
		merged, err = merged.WithServiceFrom(id, next.plan)
		if err != nil {
			return "", err
		}
	}
	for _, spec := range next.services {
		if !slices.Contains(ids, spec.ID) {
			continue
		}
		for _, dep := range spec.Requires {
			if merged.Choice(dep) != next.plan.Choice(dep) || !sameProfileConfig(merged.Config(dep), next.plan.Config(dep)) {
				return "", fmt.Errorf("service %q requires %q, whose profile binding changed. Restart the invocation to apply both bindings", spec.ID, dep)
			}
		}
		if watchContext != nil {
			spec.Start = watchedFactory(watchContext, spec.Start)
		}
		specs = append(specs, spec)
	}
	if len(specs) != len(ids) {
		return "", fmt.Errorf("profile is missing a service factory for %s", strings.Join(ids, ", "))
	}
	if err := runtime.ReplaceGroup(specs...); err != nil {
		return "", fmt.Errorf("reload %s: %w", strings.Join(ids, ", "), err)
	}
	mountedHarness.Store(&merged)
	if len(ids) == 1 {
		return fmt.Sprintf("Reloaded %s (%s).", ids[0], merged.Choice(ids[0])), nil
	}
	return "Reloaded " + strings.Join(ids, ", ") + ".", nil
}
