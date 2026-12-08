package services_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/harness/services"
)

func TestGraphValidationPrecedesStartup(t *testing.T) {
	start := func(context.Context, *services.Scope) (any, error) {
		t.Fatal("factory ran before the whole graph was validated")
		return nil, nil
	}
	for _, test := range []struct {
		name  string
		specs []services.Spec
		want  string
	}{
		{"empty ID", []services.Spec{{Start: start}}, "invalid service ID"},
		{"invalid ID", []services.Spec{{ID: " space", Start: start}}, "invalid service ID"},
		{"missing factory", []services.Spec{{ID: "ok", Start: start}, {ID: "bad"}}, "no factory"},
		{"duplicate ID", []services.Spec{{ID: "a", Start: start}, {ID: "a", Start: start}}, "duplicate service ID"},
		{"unknown dependency", []services.Spec{{ID: "a", Requires: []string{"b"}, Start: start}}, "unknown service"},
		{"self dependency", []services.Spec{{ID: "a", Requires: []string{"a"}, Start: start}}, "requires itself"},
		{"duplicate dependency", []services.Spec{{ID: "a", Start: start}, {ID: "b", Requires: []string{"a", "a"}, Start: start}}, "more than once"},
		{"cycle", []services.Spec{{ID: "independent", Start: start}, {ID: "a", Requires: []string{"c"}, Start: start}, {ID: "b", Requires: []string{"a"}, Start: start}, {ID: "c", Requires: []string{"b"}, Start: start}}, "dependency cycle"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := services.Validate(test.specs); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validation error = %v; want %q", err, test.want)
			}
			if runtime, err := services.Mount(t.Context(), test.specs); runtime != nil || err == nil {
				t.Fatalf("invalid graph mounted: %v, %v", runtime, err)
			}
		})
	}
}

func TestDependenciesStayAvailableUntilDependentCleanup(t *testing.T) {
	var calls []string
	var client *services.Scope
	var r *services.Runtime
	register := func(s *services.Scope, fn func() error) {
		t.Helper()
		if err := s.OnClose(fn); err != nil {
			t.Fatal(err)
		}
	}
	build := func(name string) services.Factory {
		return func(ctx context.Context, s *services.Scope) (any, error) {
			calls = append(calls, "+"+name)
			register(s, func() error {
				if ctx.Err() == nil {
					t.Errorf("%s still running during cleanup", name)
				}
				calls = append(calls, "-"+name)
				return nil
			})
			return name, nil
		}
	}
	specs := []services.Spec{
		{ID: "client", Requires: []string{"backend"}, Config: json.RawMessage(`{"test":true}`)},
		{ID: "unrelated", Start: build("unrelated")},
		{ID: "backend", Requires: []string{"storage"}, Start: build("backend")},
		{ID: "storage", Start: build("storage")},
	}
	specs[0].Start = func(_ context.Context, s *services.Scope) (any, error) {
		client = s
		calls = append(calls, "+client")
		check := func() {
			t.Helper()
			if v, ok := s.Lookup("backend"); !ok || v != "backend" {
				t.Errorf("dependency unavailable: %v, %t", v, ok)
			}
			for _, name := range []string{"client", "unrelated", "storage"} {
				if _, ok := s.Lookup(name); ok {
					t.Errorf("unexpected access to %q", name)
				}
			}
			if string(s.Config()) != `{"test":true}` {
				t.Errorf("config mutated: %s", s.Config())
			}
		}
		s.Config()[0] = 'x'
		check()
		register(s, func() error { calls = append(calls, "-client.1"); return nil })
		register(s, func() error {
			check()
			if r.Active("client") || !r.Active("backend") {
				t.Errorf("incorrect status during dependent cleanup")
			}
			if err := s.OnClose(func() error { return nil }); err == nil {
				t.Error("accepted a new registration during cleanup")
			}
			calls = append(calls, "-client.2")
			return nil
		})
		return nil, nil
	}
	r, err := services.Mount(t.Context(), specs)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Active("storage") || !r.Active("client") || r.Active("unknown") {
		t.Fatal("unexpected initial service status")
	}
	specs[0].Config[0] = 'z'
	specs[0].Requires[0] = "unrelated"
	if err := r.Unload("storage"); err != nil {
		t.Fatal(err)
	}
	if r.Active("storage") || r.Active("backend") || r.Active("client") || !r.Active("unrelated") {
		t.Fatal("unload did not update the active subtree")
	}
	if _, ok := client.Lookup("backend"); ok || client.Config() != nil {
		t.Fatal("disposed scope retained its bindings")
	}
	if err := r.Unload("storage"); err != nil {
		t.Fatal(err)
	}
	if err := r.Unload("invalid"); err == nil {
		t.Fatal("unknown instance accepted")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	want := []string{"+unrelated", "+storage", "+backend", "+client", "-client.2", "-client.1", "-backend", "-storage", "-unrelated"}
	if !slices.Equal(calls, want) {
		t.Fatalf("lifecycle = %v; want %v", calls, want)
	}
}

func TestMountRollsBackFailedInstance(t *testing.T) {
	failure := errors.New("factory failed")
	unsaved := errors.New("cleanup failed")
	for _, failureMode := range []string{"error", "panic", "cancel"} {
		t.Run(failureMode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls []string
			onClose := func(s *services.Scope, name string, err error) {
				t.Helper()
				if regErr := s.OnClose(func() error {
					calls = append(calls, name)
					if name == "panic" {
						panic("unwind panic")
					}
					return err
				}); regErr != nil {
					t.Fatal(regErr)
				}
			}
			r, err := services.Mount(ctx, []services.Spec{
				{ID: "first", Start: func(_ context.Context, s *services.Scope) (any, error) {
					onClose(s, "first", nil)
					return nil, nil
				}},
				{ID: "failed", Requires: []string{"first"}, Start: func(_ context.Context, s *services.Scope) (any, error) {
					if v, found := s.Lookup("first"); v != nil || !found {
						t.Fatal("nil service binding was lost")
					}
					onClose(s, "failed", unsaved)
					onClose(s, "panic", nil)
					switch failureMode {
					case "panic":
						panic("factory panic")
					case "cancel":
						cancel()
						return nil, nil
					default:
						return nil, failure
					}
				}},
			})
			if r != nil || !errors.Is(err, unsaved) || !strings.Contains(err.Error(), "unwind panic") {
				t.Fatalf("unexpected rollback: %v, %v", r, err)
			}
			switch failureMode {
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case "error":
				if !errors.Is(err, failure) {
					t.Fatal(err)
				}
			case "panic":
				if !strings.Contains(err.Error(), "factory panic") {
					t.Fatal(err)
				}
			}
			if want := []string{"panic", "failed", "first"}; !slices.Equal(calls, want) {
				t.Fatalf("rollback = %v", calls)
			}
		})
	}
}

func TestRacingShutdownRunsEachCleanupOnce(t *testing.T) {
	var called atomic.Int64
	entered, release := make(chan struct{}), make(chan struct{})
	failure := errors.New("resource close")
	r, err := services.Mount(t.Context(), []services.Spec{{ID: "root", Start: func(_ context.Context, s *services.Scope) (any, error) {
		return nil, s.OnClose(func() error {
			called.Add(1)
			close(entered)
			<-release
			return failure
		})
	}}})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	first := make(chan error, 1)
	wg.Go(func() { first <- r.Close() })
	<-entered
	if r.Active("root") {
		t.Fatal("status lookup blocked on cleanup or reported a disposed service")
	}
	other := make(chan error, 1)
	wg.Go(func() { other <- r.Close() })
	unload := make(chan error, 1)
	wg.Go(func() { unload <- r.Unload("root") })
	close(release)
	wg.Wait()
	if !errors.Is(<-first, failure) || !errors.Is(<-other, failure) || <-unload != nil || called.Load() != 1 {
		t.Fatalf("racing calls lost close result or ran %d cleanups", called.Load())
	}
}
