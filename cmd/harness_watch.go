package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/harness/services"
	"github.com/spf13/cobra"
)

func init() {
	webCmd.Flags().Bool("watch-profile", false, "Watch the resolved profile and reload changed, unconsumed services")
}

// Poll the same composition used for startup and manual reload. This follows
// nested bundles, trust decisions and file replacement, including optional
// sources which were absent when the web host started.
func watchWebProfile(ctx context.Context, cmd *cobra.Command) (func(), error) {
	enabled, err := cmd.Flags().GetBool("watch-profile")
	if err != nil {
		return nil, err
	}
	if !enabled {
		return func() {}, nil
	}
	runtime, plan := invocationServices(), mountedHarness.Load()
	if runtime == nil || plan == nil {
		return nil, errors.New("profile watching requires a mounted harness")
	}
	return startProfileWatch(ctx, runtime, *plan, 500*time.Millisecond, func() (harnessBoot, error) {
		return composeHarness(installedHarnessBundle, false)
	}, func(message string) { _, _ = fmt.Fprintln(cmd.ErrOrStderr(), message) }), nil
}

func profileDigest(rows []profile.Row, err error) [32]byte {
	if err != nil {
		return sha256.Sum256([]byte("error " + err.Error()))
	}
	// The profile loader only returns validated JSON RawMessages. Encoding
	// compacts their insignificant whitespace before taking the fingerprint.
	b, _ := json.Marshal(rows)
	return sha256.Sum256(b)
}

func startProfileWatch(ctx context.Context, runtime *services.Runtime, initial profile.Plan, interval time.Duration, read func() (harnessBoot, error), report func(string)) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	handled := profileDigest(initial.Rows(), nil)
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		pending := handled
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			next, err := read()
			digest := profileDigest(next.plan.Rows(), err)
			if digest != pending {
				// Require two matching observations so a burst of file updates
				// has a chance to settle across all included profiles.
				pending = digest
				continue
			}
			if digest == handled || ctx.Err() != nil {
				continue
			}
			handled = digest
			if err != nil {
				report("Profile reload: " + err.Error())
				continue
			}
			for _, message := range reloadProfileChanges(ctx, runtime, next) {
				report(message)
			}
		}
	}()
	return func() { cancel(); <-done }
}

func reloadProfileChanges(ctx context.Context, runtime *services.Runtime, next harnessBoot) []string {
	serviceReloadMu.Lock()
	defer serviceReloadMu.Unlock()
	current := mountedHarness.Load()
	if current == nil || invocationServices() != runtime {
		return nil
	}
	candidates := make(map[string]profile.Row)
	for _, row := range next.plan.Rows() {
		candidates[row.ID] = row
	}
	var messages, pending []string
	for _, old := range current.Rows() {
		if ctx.Err() != nil {
			break
		}
		row, exists := candidates[old.ID]
		delete(candidates, old.ID)
		if exists && old.Kind == row.Kind && old.Enabled == row.Enabled && old.Plugin == row.Plugin && slices.Equal(old.Requires, row.Requires) && sameProfileConfig(old.Config, row.Config) {
			continue
		}
		if old.Kind != "service" || !old.Enabled || !exists || row.Kind != "service" || !row.Enabled || !runtime.Active(old.ID) {
			pending = append(pending, old.ID)
			continue
		}
		message, err := replaceMountedService(ctx, runtime, old.ID, next)
		if err != nil {
			message = "Profile reload: " + err.Error()
		}
		messages = append(messages, message)
	}
	if ctx.Err() == nil {
		for id := range candidates {
			pending = append(pending, id)
		}
		if len(pending) > 0 {
			slices.Sort(pending)
			messages = append(messages, "Restart Reflect to apply profile changes to "+strings.Join(pending, ", ")+".")
		}
	}
	return messages
}

// A replacement may be waiting on resources while the web host shuts down.
// Observe host cancellation during startup and let the runtime own the service
// context for the rest of its lifetime.
func watchedFactory(host context.Context, start services.Factory) services.Factory {
	return func(parent context.Context, scope *services.Scope) (any, error) {
		if err := host.Err(); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithCancel(parent)
		stop := context.AfterFunc(host, cancel)
		defer stop()
		if err := scope.OnClose(func() error { cancel(); return nil }); err != nil {
			cancel()
			return nil, err
		}
		value, err := start(ctx, scope)
		if err == nil {
			err = ctx.Err()
		}
		return value, err
	}
}

func sameProfileConfig(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var first, second bytes.Buffer
	return json.Compact(&first, a) == nil && json.Compact(&second, b) == nil && bytes.Equal(first.Bytes(), second.Bytes())
}
