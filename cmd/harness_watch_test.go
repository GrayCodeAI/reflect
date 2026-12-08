package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/harness/services"
)

func TestWebProfileWatchReloadsOnlyUnconsumedServices(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", cfg)
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CACHE_DIR", t.TempDir())
	t.Setenv("REFLECT_PROFILE", "default")
	prevPlan := mountedHarness.Swap(nil)
	t.Cleanup(func() { mountedHarness.Store(prevPlan) })
	dir := filepath.Join(cfg, "harness", "bundles")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "harness", "patch.json"), []byte(`{"bundles":["team"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(free, bound string) error {
		src := fmt.Sprintf(`{"plugins":[{"id":"team.free","plugin":"test.watch","config":%q},{"id":"team.bound","plugin":"test.watch","config":%q},{"id":"prompt","plugin":"prompt.service","config":{"service":"team.bound"}}]}`, free, bound)
		path := filepath.Join(dir, "team.json")
		if err := os.WriteFile(path+".next", []byte(src), 0o600); err != nil {
			return err
		}
		return os.Rename(path+".next", path)
	}
	if err := write("old", "held"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var starts, stops []string
	started := make(chan string, 16)
	plugin := engine.HarnessPlugin{Name: "test.watch", ValidateConfig: func(b json.RawMessage) error { return json.Unmarshal(b, new(string)) }, Service: func(startCtx context.Context, scope *services.Scope) (any, error) {
		var value string
		if err := json.Unmarshal(scope.Config(), &value); err != nil {
			return nil, err
		}
		mu.Lock()
		starts = append(starts, value)
		mu.Unlock()
		started <- value
		if err := scope.OnClose(func() error { mu.Lock(); defer mu.Unlock(); stops = append(stops, value); return nil }); err != nil {
			return nil, err
		}
		if value == "wait-for-shutdown" {
			<-startCtx.Done()
			return nil, startCtx.Err()
		}
		return value, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	prevCtx, prevErr := webCmd.Context(), webCmd.ErrOrStderr()
	flag := webCmd.Flags().Lookup("watch-profile")
	initialValue, changed := flag.Value.String(), flag.Changed
	t.Cleanup(func() {
		webCmd.SetContext(prevCtx)
		webCmd.SetErr(prevErr)
		_ = flag.Value.Set(initialValue)
		flag.Changed = changed
	})
	webCmd.SetContext(ctx)
	webCmd.SetErr(io.Discard)
	if err := webCmd.Flags().Set("watch-profile", "true"); err != nil {
		t.Fatal(err)
	}
	err := withNativeHarness([]engine.HarnessPlugin{plugin}, func() error {
		boot, err := composeHarness(installedHarnessBundle, false)
		if err != nil {
			return err
		}
		if err := mountCommandHarness(webCmd, boot.plan, boot.services); err != nil {
			return err
		}
		stop, err := watchWebProfile(ctx, webCmd)
		if err != nil {
			return err
		}
		defer stop()
		if err := write("replacement", "blocked"); err != nil {
			return err
		}
		deadline := time.After(10 * time.Second)
	waitForReplacement:
		for {
			select {
			case v := <-started:
				if v == "blocked" {
					return fmt.Errorf("host-bound service replaced")
				}
				if v == "replacement" {
					break waitForReplacement
				}
			case <-deadline:
				return fmt.Errorf("profile edit did not replace standalone service")
			}
		}
		// An identical atomic rename changes inode and mtime, not the effective profile.
		if err := write("replacement", "blocked"); err != nil {
			return err
		}
		select {
		case v := <-started:
			return fmt.Errorf("unexpected restart %q", v)
		case <-time.After(1200 * time.Millisecond):
		}
		plan := mountedHarness.Load()
		if string(plan.Config("team.free")) != `"replacement"` || string(plan.Config("team.bound")) != `"held"` {
			return fmt.Errorf("mounted bindings changed incorrectly")
		}
		if err := write("wait-for-shutdown", "blocked"); err != nil {
			return err
		}
		select {
		case v := <-started:
			if v != "wait-for-shutdown" {
				return fmt.Errorf("unexpected startup %q", v)
			}
		case <-time.After(10 * time.Second):
			return fmt.Errorf("blocking replacement did not start")
		}
		cancel()
		joined := make(chan struct{})
		go func() { stop(); close(joined) }()
		select {
		case <-joined:
		case <-time.After(5 * time.Second):
			t.Fatal("watcher did not join a canceled service startup")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(starts) != 4 || len(stops) != 4 {
		t.Fatalf("service lifetime starts=%v stops=%v", starts, stops)
	}
}

func TestProfileWatchReportsOnlyStableInvalidInputs(t *testing.T) {
	// A valid observation reloads against the mounted harness. Clear any plan an
	// earlier test or command left mounted so only the watch's own reports count.
	previous := mountedHarness.Swap(nil)
	t.Cleanup(func() { mountedHarness.Store(previous) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	observations := make(chan error)
	reported := make(chan string, 8)
	read := func() (harnessBoot, error) {
		select {
		case err := <-observations:
			return harnessBoot{}, err
		case <-ctx.Done():
			return harnessBoot{}, ctx.Err()
		}
	}
	stop := startProfileWatch(ctx, nil, profile.Plan{}, time.Millisecond, read, func(s string) { reported <- s })
	defer stop()
	first, second := errors.New("partially written"), errors.New("invalid binding")
	for _, err := range []error{first, nil, second, second, second, nil, nil} {
		select {
		case observations <- err:
		case <-ctx.Done():
			t.Fatal("watch did not consume profile changes")
		}
	}
	stop()
	if len(reported) != 1 {
		t.Fatalf("reported %d changes, expected one", len(reported))
	}
	if msg := <-reported; !strings.Contains(msg, second.Error()) {
		t.Fatalf("reported %q", msg)
	}
}
