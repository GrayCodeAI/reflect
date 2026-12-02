package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
)

// MountRealm starts a private service graph owned by this runtime. Local IDs
// may be reused in siblings. Only explicitly imported parent services are
// visible, and each factory must still declare its own dependencies in Requires.
func (r *Runtime) MountRealm(name string, imports []string, specs ...Spec) (*Runtime, error) {
	lock := r.lifecycle()
	lock.Lock()
	defer lock.Unlock()
	if r.closed || r.ctx == nil {
		return nil, errors.New("parent service runtime is not active")
	}
	if !serviceID.MatchString(name) || r.children[name] != nil {
		return nil, fmt.Errorf("invalid or already mounted realm %q", name)
	}
	borrowed := make(map[string]bool, len(imports))
	graph := make([]Spec, 0, len(imports)+len(specs))
	for _, id := range imports {
		node := r.nodes[id]
		if node == nil {
			return nil, fmt.Errorf("realm %q imports inactive or unknown service %q", name, id)
		}
		if borrowed[id] {
			return nil, fmt.Errorf("realm %q imports service %q more than once", name, id)
		}
		borrowed[id] = true
		value := node.value
		graph = append(graph, Spec{ID: id, Start: func(context.Context, *Scope) (any, error) { return value, nil }})
	}
	child, err := Mount(r.ctx, append(graph, specs...))
	if err != nil {
		return nil, fmt.Errorf("mount realm %q: %w", name, err)
	}
	child.tree, child.parent, child.name, child.imports = lock, r, name, borrowed
	r.stateMu.Lock()
	if r.children == nil {
		r.children = make(map[string]*Runtime)
	}
	r.children[name] = child
	r.childOrder = append(r.childOrder, name)
	r.stateMu.Unlock()
	return child, nil
}

// RealmNames lists direct children in creation order and is safe in cleanup callbacks.
func (r *Runtime) RealmNames() []string {
	r.stateMu.RLock()
	defer r.stateMu.RUnlock()
	return slices.Clone(r.childOrder)
}

func (r *Runtime) closeLocked() error {
	if r.closed {
		return r.closeErr
	}
	var errs []error
	for len(r.childOrder) != 0 {
		name := r.childOrder[len(r.childOrder)-1]
		if err := r.children[name].closeLocked(); err != nil {
			errs = append(errs, fmt.Errorf("close realm %q: %w", name, err))
		}
	}
	errs = append(errs, r.stop(nil))
	r.closeErr = errors.Join(errs...)
	r.closed = true
	if p := r.parent; p != nil {
		p.stateMu.Lock()
		delete(p.children, r.name)
		p.childOrder = slices.DeleteFunc(p.childOrder, func(name string) bool { return name == r.name })
		p.stateMu.Unlock()
		r.parent = nil
	}
	return r.closeErr
}

func (r *Runtime) checkDelegates(remove map[string]bool) error {
	for _, name := range r.childOrder {
		child := r.children[name]
		for _, id := range r.order {
			if remove[id] && child.imports[id] {
				return fmt.Errorf("service %q is delegated to active realm %q", id, name)
			}
		}
	}
	return nil
}

// Replace restarts a live, unconsumed local service from a new spec. The old
// instance is disposed before starting the new one, allowing exclusive resources.
// A failed start restores the previous spec after cleaning up the attempted
// instance. A cleanup failure leaves the row inactive and is reported.
func (r *Runtime) Replace(spec Spec) error {
	lock := r.lifecycle()
	lock.Lock()
	defer lock.Unlock()
	old := r.nodes[spec.ID]
	if r.closed || old == nil || r.imports[spec.ID] {
		return fmt.Errorf("service %q is not an active local service", spec.ID)
	}
	if spec.Start == nil {
		return fmt.Errorf("service %q has no factory", spec.ID)
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	selected := map[string]bool{spec.ID: true}
	if err := r.checkDelegates(selected); err != nil {
		return err
	}
	for _, id := range r.order {
		if node := r.nodes[id]; node != nil && slices.Contains(node.spec.Requires, spec.ID) {
			return fmt.Errorf("service %q is in use by %q", spec.ID, id)
		}
	}
	seen := make(map[string]bool, len(spec.Requires))
	for _, id := range spec.Requires {
		if id == spec.ID || seen[id] || r.nodes[id] == nil {
			return fmt.Errorf("service %q has invalid or inactive dependency %q", spec.ID, id)
		}
		seen[id] = true
	}
	spec.Requires = slices.Clone(spec.Requires)
	spec.Config = bytes.Clone(spec.Config)
	if err := r.stop(selected); err != nil {
		return err
	}
	node, err := r.launch(spec)
	if err != nil {
		var dirty *startupCleanupError
		if errors.As(err, &dirty) {
			return err
		}
		var restoreErr error
		node, restoreErr = r.launch(old.spec)
		if restoreErr != nil {
			return errors.Join(err, fmt.Errorf("restore previous service %q: %w", spec.ID, restoreErr))
		}
	}
	r.stateMu.Lock()
	r.nodes[spec.ID] = node
	r.stateMu.Unlock()
	// A replacement may depend on a service declared later than the old one.
	// This unconsumed node is ready after each of its dependencies.
	index := slices.Index(r.order, spec.ID)
	r.order = append(slices.Delete(r.order, index, index+1), spec.ID)
	return err
}

type startupCleanupError struct{ cause error }

func (e *startupCleanupError) Error() string {
	return "cleanup of attempted service: " + e.cause.Error()
}
func (e *startupCleanupError) Unwrap() error { return e.cause }
