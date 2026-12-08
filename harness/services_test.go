package harness_test

import (
	"context"
	"slices"
	"testing"

	"github.com/GrayCodeAI/reflect/harness"
)

func TestStandaloneServiceDependentsUnload(t *testing.T) {
	var stopped []string
	provide := func(name string) harness.ServiceFactory {
		return func(_ context.Context, scope *harness.ServiceScope) (any, error) {
			return name, scope.OnClose(func() error {
				stopped = append(stopped, name)
				return nil
			})
		}
	}

	var consumerScope *harness.ServiceScope
	graph, err := harness.MountServices(
		t.Context(),
		harness.ServiceSpec{ID: "customer", Requires: []string{"greeting"}, Start: func(_ context.Context, scope *harness.ServiceScope) (any, error) {
			consumerScope = scope
			if value, ok := harness.LookupService[string](scope, "greeting"); !ok || value != "hello" {
				t.Fatalf("mounted greeting = %q, %v", value, ok)
			}
			if _, ok := harness.LookupService[int](scope, "greeting"); ok {
				t.Fatal("unexpected type match")
			}
			if _, ok := harness.LookupService[string](scope, "other"); ok {
				t.Fatal("undeclared dependency visible")
			}
			return provide("customer")(t.Context(), scope)
		}},
		harness.ServiceSpec{ID: "greeting", Start: provide("hello")},
		harness.ServiceSpec{ID: "other", Start: provide("other")},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := graph.Unload("greeting"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stopped, []string{"customer", "hello"}) {
		t.Fatalf("unload order = %v", stopped)
	}
	if _, ok := harness.LookupService[string](consumerScope, "greeting"); ok {
		t.Fatal("unloaded consumer retained its dependency")
	}
	if err := graph.Close(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stopped, []string{"customer", "hello", "other"}) {
		t.Fatalf("close order = %v", stopped)
	}
}
