// Package services owns the startup and teardown of a profile's named services.
package services

import (
	"bytes"
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Factory starts one service. Its returned value is available to its dependents.
// The context is canceled before this service's cleanup callbacks run.
type Factory func(context.Context, *Scope) (any, error)

// Spec declares one service instance. Requires contains the IDs this instance
// can look up. Multiple instances may use the same factory.
type Spec struct {
	ID       string
	Requires []string
	Config   json.RawMessage
	Start    Factory
}

// Scope exposes the current instance's declared dependencies, configuration
// and cleanup registration. A retained scope loses its bindings after teardown.
type Scope struct {
	mu      sync.RWMutex
	deps    map[string]any
	config  json.RawMessage
	cleanup []func() error
	closing bool
}

// Lookup returns a directly required service's value. Dependencies remain
// available while this instance's cleanup callbacks are running.
func (s *Scope) Lookup(id string) (any, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	value, ok := s.deps[id]
	return value, ok
}

// Config returns a private copy of the instance's configuration.
func (s *Scope) Config() json.RawMessage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return bytes.Clone(s.config)
}

// OnClose registers a callback to run once in reverse registration order,
// including when the factory returns an error after acquiring resources.
func (s *Scope) OnClose(fn func() error) error {
	if fn == nil {
		return errors.New("nil service cleanup")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return errors.New("service scope is closing")
	}
	s.cleanup = append(s.cleanup, fn)
	return nil
}

var serviceID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Validate checks the entire graph before any factory runs.
func Validate(specs []Spec) error {
	_, err := startupOrder(specs)
	return err
}

// A min-heap of positions preserves declaration order among ready services.
type readyServices []int

func (q readyServices) Len() int           { return len(q) }
func (q readyServices) Less(i, j int) bool { return q[i] < q[j] }
func (q readyServices) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *readyServices) Push(x any) {
	*q = append(*q, x.(int)) //nolint:errcheck // Only declaration indices are pushed onto this private heap.
}

func (q *readyServices) Pop() any {
	last := len(*q) - 1
	x := (*q)[last]
	*q = (*q)[:last]
	return x
}

func startupOrder(specs []Spec) ([]int, error) {
	indices := make(map[string]int, len(specs))
	for i, s := range specs {
		if !serviceID.MatchString(s.ID) {
			return nil, fmt.Errorf("invalid service ID %q", s.ID)
		}
		if _, found := indices[s.ID]; found {
			return nil, fmt.Errorf("duplicate service ID %q", s.ID)
		}
		if s.Start == nil {
			return nil, fmt.Errorf("service %q has no factory", s.ID)
		}
		indices[s.ID] = i
	}
	needed := make([]int, len(specs))
	users := make([][]int, len(specs))
	var ready readyServices
	for i, s := range specs {
		seen := make(map[string]bool, len(s.Requires))
		for _, dep := range s.Requires {
			j, ok := indices[dep]
			switch {
			case !ok:
				return nil, fmt.Errorf("service %q requires unknown service %q", s.ID, dep)
			case i == j:
				return nil, fmt.Errorf("service %q requires itself", s.ID)
			case seen[dep]:
				return nil, fmt.Errorf("service %q requires %q more than once", s.ID, dep)
			}
			seen[dep] = true
			users[j] = append(users[j], i)
		}
		needed[i] = len(s.Requires)
		if needed[i] == 0 {
			heap.Push(&ready, i)
		}
	}
	order := make([]int, 0, len(specs))
	for ready.Len() > 0 {
		i := heap.Pop(&ready).(int) //nolint:errcheck // readyServices.Pop returns an int.
		order = append(order, i)
		for _, j := range users[i] {
			needed[j]--
			if needed[j] == 0 {
				heap.Push(&ready, j)
			}
		}
	}
	if len(order) != len(specs) {
		var blocked []string
		for i, count := range needed {
			if count > 0 {
				blocked = append(blocked, specs[i].ID)
			}
		}
		return nil, fmt.Errorf("service dependency cycle blocks %s", strings.Join(blocked, ", "))
	}
	return order, nil
}

type instance struct {
	scope  *Scope
	cancel context.CancelFunc
	value  any
	spec   Spec
}

// Runtime owns a mounted service graph. Unload and Close serialize with each
// other. Factories and cleanup callbacks may read status and use their scope.
// They must not perform lifecycle operations on this runtime or its relatives.
type Runtime struct {
	mu         sync.Mutex
	tree       *sync.Mutex  // a hierarchy serializes lifecycle changes on the root lock
	stateMu    sync.RWMutex // protects nodes from concurrent status reads during unload
	ctx        context.Context
	parent     *Runtime
	name       string
	imports    map[string]bool
	children   map[string]*Runtime
	childOrder []string
	order      []string
	nodes      map[string]*instance
	closed     bool
	closeErr   error
}

// Mount validates the graph, starts dependencies first, and rolls back every
// attempted instance if startup fails or its context is canceled. The caller
// owns the resulting runtime and should close it when the invocation ends.
func Mount(ctx context.Context, specs []Spec) (*Runtime, error) {
	// Keep a validated snapshot. A factory can hold a reference to the caller's
	// spec slice, but cannot change another instance's bindings during startup.
	specs = slices.Clone(specs)
	for i := range specs {
		specs[i].Requires = slices.Clone(specs[i].Requires)
		specs[i].Config = bytes.Clone(specs[i].Config)
	}
	order, err := startupOrder(specs)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, errors.New("nil service mount context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := &Runtime{nodes: make(map[string]*instance, len(specs)), ctx: ctx}
	for _, i := range order {
		s := specs[i]
		node, err := r.launch(s)
		if err != nil {
			return nil, errors.Join(err, r.Close())
		}
		r.nodes[s.ID] = node
		r.order = append(r.order, s.ID)
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, r.Close())
	}
	return r, nil
}

func (r *Runtime) launch(spec Spec) (*instance, error) {
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	deps := make(map[string]any, len(spec.Requires))
	for _, id := range spec.Requires {
		deps[id] = r.nodes[id].value
	}
	ctx, cancel := context.WithCancel(r.ctx)
	node := &instance{scope: &Scope{deps: deps, config: spec.Config}, cancel: cancel, spec: spec}
	var err error
	node.value, err = start(ctx, node.scope, spec.Start)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		err = fmt.Errorf("start service %q: %w", spec.ID, err)
		if cleanupErr := node.close(); cleanupErr != nil {
			err = errors.Join(err, &startupCleanupError{cleanupErr})
		}
		return nil, err
	}
	return node, nil
}

func (r *Runtime) lifecycle() *sync.Mutex {
	if r.tree != nil {
		return r.tree
	}
	return &r.mu
}

func start(ctx context.Context, scope *Scope, factory Factory) (value any, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("factory panicked: %v", p)
		}
	}()
	return factory(ctx, scope)
}

// Active reports whether id is mounted. A service becomes inactive before its
// cleanup starts; its dependencies stay active until their own teardown. This
// method is safe inside cleanup callbacks.
func (r *Runtime) Active(id string) bool {
	r.stateMu.RLock()
	defer r.stateMu.RUnlock()
	return r.nodes[id] != nil
}

// Unload removes the service and all active services that depend on it,
// directly or transitively. Dependents are cleaned up before their providers.
// Unloading a known instance twice is safe.
func (r *Runtime) Unload(id string) error {
	lock := r.lifecycle()
	lock.Lock()
	defer lock.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return fmt.Errorf("unknown service %q", id)
	}
	if node == nil {
		return nil
	}
	if r.imports[id] {
		return fmt.Errorf("service %q belongs to the parent realm", id)
	}
	remove := map[string]bool{id: true}
	for _, name := range r.order {
		if n := r.nodes[name]; n != nil {
			for _, dep := range n.spec.Requires {
				if remove[dep] {
					remove[name] = true
					break
				}
			}
		}
	}
	if err := r.checkDelegates(remove); err != nil {
		return err
	}
	return r.stop(remove)
}

// Close tears down all remaining services in reverse startup order. Repeated
// calls wait for and return the result of the original teardown.
func (r *Runtime) Close() error {
	lock := r.lifecycle()
	lock.Lock()
	defer lock.Unlock()
	return r.closeLocked()
}

// stop runs with r.mu held; a nil selection means all active nodes.
func (r *Runtime) stop(selected map[string]bool) error {
	var errs []error
	for _, name := range slices.Backward(r.order) {
		node := r.nodes[name]
		if node == nil || (selected != nil && !selected[name]) {
			continue
		}
		r.stateMu.Lock()
		r.nodes[name] = nil
		r.stateMu.Unlock()
		if err := node.close(); err != nil {
			errs = append(errs, fmt.Errorf("close service %q: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func (n *instance) close() error {
	s := n.scope
	s.mu.Lock()
	s.closing = true
	callbacks := s.cleanup
	s.cleanup = nil
	s.mu.Unlock()

	n.cancel()
	var errs []error
	for _, fn := range slices.Backward(callbacks) {
		if err := cleanup(fn); err != nil {
			errs = append(errs, err)
		}
	}
	s.mu.Lock()
	s.deps = nil
	s.config = nil
	s.mu.Unlock()
	return errors.Join(errs...)
}

func cleanup(fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("cleanup panicked: %v", p)
		}
	}()
	return fn()
}
