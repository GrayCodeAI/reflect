package services_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/harness/services"
)

func TestRealmDelegationAndIndependentLifetime(t *testing.T) {
	var closed []string
	provide := func(name string) services.Factory {
		return func(_ context.Context, s *services.Scope) (any, error) {
			return name, s.OnClose(func() error { closed = append(closed, name); return nil })
		}
	}
	root, err := services.Mount(t.Context(), []services.Spec{
		{ID: "storage", Start: provide("storage")},
		{ID: "db", Requires: []string{"storage"}, Start: provide("db")},
		{ID: "secret", Start: provide("secret")},
	})
	if err != nil {
		t.Fatal(err)
	}
	create := func(parent *services.Runtime, name string) *services.Runtime {
		t.Helper()
		child, err := parent.MountRealm(name, []string{"db"}, services.Spec{
			ID: "local", Requires: []string{"db"}, Start: func(ctx context.Context, s *services.Scope) (any, error) {
				if v, ok := s.Lookup("db"); !ok || v != "db" {
					t.Fatalf("missing imported value: %v, %t", v, ok)
				}
				if _, ok := s.Lookup("secret"); ok {
					t.Fatal("undeclared parent binding visible")
				}
				return provide(name)(ctx, s)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return child
	}
	a, b := create(root, "first"), create(root, "second")
	grandchild := create(a, "nested")
	if !slices.Equal(root.RealmNames(), []string{"first", "second"}) || !slices.Equal(a.RealmNames(), []string{"nested"}) {
		t.Fatal("unstable realm order")
	}
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"duplicate sibling", func() error { _, err := root.MountRealm("second", nil); return err }},
		{"no implicit parent import", func() error {
			_, err := root.MountRealm("third", nil, services.Spec{ID: "u", Requires: []string{"db"}, Start: provide("unused")})
			return err
		}},
		{"unknown import", func() error { _, err := root.MountRealm("third", []string{"typo"}); return err }},
		{"duplicate import", func() error { _, err := root.MountRealm("third", []string{"db", "db"}); return err }},
		{"alias collision", func() error {
			_, err := root.MountRealm("third", []string{"db"}, services.Spec{ID: "db", Start: provide("unused")})
			return err
		}},
		{"unload imported", func() error { return a.Unload("db") }},
		{"unload borrowed cascade", func() error { return root.Unload("storage") }},
		{"reload borrowed", func() error { return root.Replace(services.Spec{ID: "db", Start: provide("bad")}) }},
	} {
		if err := tc.run(); err == nil {
			t.Errorf("%s succeeded", tc.name)
		}
	}
	if err := a.Close(); err != nil || !b.Active("local") || grandchild.Active("local") || !root.Active("db") {
		t.Fatalf("child teardown interfered with sibling or parent: %v", err)
	}
	reused := create(root, "first")
	if err := root.Close(); err != nil || reused.Active("local") || b.Active("local") || len(root.RealmNames()) != 0 {
		t.Fatalf("parent teardown leaked children: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(closed, []string{"nested", "first", "first", "second", "secret", "db", "storage"}) {
		t.Fatalf("cleanup order: %v", closed)
	}
}

func TestReplaceValidatesRestoresAndReorders(t *testing.T) {
	var calls []string
	factory := func(_ context.Context, s *services.Scope) (any, error) {
		config := string(s.Config())
		calls = append(calls, "+"+config)
		if err := s.OnClose(func() error {
			calls = append(calls, "-"+config)
			if config == "dirty" {
				return errors.New("leaked resource")
			}
			return nil
		}); err != nil {
			return nil, err
		}
		if config == "bad" || config == "dirty" {
			return nil, fmt.Errorf("unavailable %s", config)
		}
		if config == "new" {
			if v, ok := s.Lookup("after"); !ok || v != "shared" {
				t.Fatalf("replacement has wrong dependency: %v", v)
			}
		}
		return config, nil
	}
	old := services.Spec{ID: "leaf", Config: []byte("old"), Start: factory}
	root, err := services.Mount(t.Context(), []services.Spec{old, {ID: "after", Config: []byte("shared"), Start: factory}})
	if err != nil {
		t.Fatal(err)
	}
	bad := services.Spec{ID: "leaf", Config: []byte("bad"), Start: factory}
	bad.Requires = []string{"absent"}
	if err := root.Replace(bad); err == nil || len(calls) != 2 {
		t.Fatalf("invalid replacement ran callbacks: %v %v", err, calls)
	}
	bad.Requires = nil
	if err := root.Replace(bad); err == nil || !root.Active("leaf") {
		t.Fatalf("failed replacement did not restore previous instance: %v", err)
	}
	replacement := services.Spec{ID: "leaf", Config: []byte("new"), Start: factory, Requires: []string{"after"}}
	if err := root.Replace(replacement); err != nil {
		t.Fatal(err)
	}
	replacement.Config[0] = 'x'
	replacement.Requires[0] = "changed"
	if err := root.Replace(services.Spec{ID: "after", Start: factory}); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("replaced provider with active consumer: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"+old", "+shared", "-old", "+bad", "-bad", "+old", "-old", "+new", "-new", "-shared"}; !slices.Equal(calls, want) {
		t.Fatalf("replacement order: %v", calls)
	}
	root, err = services.Mount(t.Context(), []services.Spec{old})
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Replace(services.Spec{ID: "leaf", Config: []byte("dirty"), Start: factory}); err == nil ||
		!strings.Contains(err.Error(), "leaked resource") || root.Active("leaf") {
		t.Fatalf("cleanup failure was not isolated: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentRealmCloseAndReload(t *testing.T) {
	spec := services.Spec{ID: "leaf", Start: func(context.Context, *services.Scope) (any, error) { return nil, nil }}
	root, err := services.Mount(t.Context(), []services.Spec{spec})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			child, err := root.MountRealm(fmt.Sprintf("r%d", i), []string{"leaf"})
			if err == nil {
				_ = child.Close()
			}
			_ = root.Replace(spec)
			_ = root.RealmNames()
		})
	}
	wg.Go(func() { _ = root.Close() })
	wg.Wait()
	if len(root.RealmNames()) != 0 || root.Active("leaf") {
		t.Fatal("leaked resources after concurrent close")
	}
}

func TestReplaceGroupRestoresTheGraphAndPreservesUnrelatedServices(t *testing.T) {
	var calls []string
	makeSpec := func(id, version, dependency string) services.Spec {
		spec := services.Spec{ID: id}
		if dependency != "" {
			spec.Requires = []string{dependency}
		}
		spec.Start = func(_ context.Context, scope *services.Scope) (any, error) {
			name := id + version
			value := name
			if dependency != "" {
				parent, ok := scope.Lookup(dependency)
				if !ok {
					return nil, fmt.Errorf("missing %s", dependency)
				}
				value = fmt.Sprintf("%s/%v", name, parent)
			}
			calls = append(calls, "+"+value)
			if err := scope.OnClose(func() error { calls = append(calls, "-"+name); return nil }); err != nil {
				return nil, err
			}
			if version == "bad" {
				return nil, errors.New("rejected configuration")
			}
			return value, nil
		}
		return spec
	}
	a, b, c := makeSpec("a", "1", ""), makeSpec("b", "1", "a"), makeSpec("c", "1", "b")
	root, err := services.Mount(t.Context(), []services.Spec{a, b, c, makeSpec("other", "1", "")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	calls = nil
	nextA, nextB, nextC := makeSpec("a", "2", ""), makeSpec("b", "2", "a"), makeSpec("c", "2", "b")
	if err := root.ReplaceGroup(nextA, nextB); err == nil {
		t.Fatal("omitted consumer accepted")
	}
	if err := root.ReplaceGroup(makeSpec("a", "2", "c"), nextB, nextC); err == nil {
		t.Fatal("cycle accepted")
	}
	child, err := root.MountRealm("child", []string{"b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := root.ReplaceGroup(nextA, nextB, nextC); err == nil {
		t.Fatal("leased provider replaced")
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatalf("preflight invoked factories or cleanup: %v", calls)
	}

	if err := root.ReplaceGroup(nextC, nextA, nextB); err != nil {
		t.Fatal(err)
	}
	want := []string{"-c1", "-b1", "-a1", "+a2", "+b2/a2", "+c2/b2/a2"}
	if !slices.Equal(calls, want) {
		t.Fatalf("replace got %v; want %v", calls, want)
	}

	calls = nil
	if err := root.ReplaceGroup(makeSpec("a", "3", ""), makeSpec("b", "bad", "a"), nextC); err == nil {
		t.Fatal("expected a failed replacement")
	}
	want = []string{"-c2", "-b2", "-a2", "+a3", "+bbad/a3", "-bbad", "-a3", "+a2", "+b2/a2", "+c2/b2/a2"}
	if !slices.Equal(calls, want) || !root.Active("other") {
		t.Fatalf("restore got %v; want %v and unaffected sibling", calls, want)
	}
}
