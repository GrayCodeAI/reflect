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
func (r *Runtime) Replace(spec Spec) error { return r.ReplaceGroup(spec) }

// ReplaceGroup reloads explicitly named services together. Every live consumer
// of a replaced service must be included. Active child imports keep their lease.
// The complete replacement graph is validated before the first disposer runs.
func (r *Runtime) ReplaceGroup(replacements ...Spec) error {
	lock := r.lifecycle()
	lock.Lock()
	defer lock.Unlock()
	if r.closed || r.ctx == nil || len(replacements) == 0 {
		return errors.New("service reload requires a live runtime and at least one replacement")
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}

	changed := make(map[string]Spec, len(replacements))
	selected := make(map[string]bool, len(replacements))
	for _, spec := range replacements {
		if selected[spec.ID] || r.nodes[spec.ID] == nil || r.imports[spec.ID] {
			return fmt.Errorf("duplicate or inactive local service %q", spec.ID)
		}
		spec.Requires = slices.Clone(spec.Requires)
		spec.Config = bytes.Clone(spec.Config)
		selected[spec.ID], changed[spec.ID] = true, spec
	}
	if err := r.checkDelegates(selected); err != nil {
		return err
	}
	var graph, previous []Spec
	var keep []string
	for _, id := range r.order {
		node := r.nodes[id]
		if node == nil {
			continue
		}
		if spec, ok := changed[id]; ok {
			graph = append(graph, spec)
			previous = append(previous, node.spec)
			continue
		}
		for _, dep := range node.spec.Requires {
			if selected[dep] {
				return fmt.Errorf("service %q is in use by %q", dep, id)
			}
		}
		keep = append(keep, id)
		graph = append(graph, node.spec)
	}
	order, err := startupOrder(graph)
	if err != nil {
		return err
	}
	var next []Spec
	for _, i := range order {
		if selected[graph[i].ID] {
			next = append(next, graph[i])
		}
	}
	originalOrder := r.order
	if err := r.stop(selected); err != nil {
		return err
	}
	// Existing dependencies are ready. Append the replacements in the newly
	// validated order so partial cleanup always stops consumers first.
	r.order = keep
	for _, spec := range next {
		r.order = append(r.order, spec.ID)
	}
	err = r.startGroup(next)
	if err == nil {
		return nil
	}
	cleanupErr := r.stop(selected)
	var dirty *startupCleanupError
	if cleanupErr != nil || errors.As(err, &dirty) {
		return errors.Join(err, cleanupErr)
	}
	r.order = originalOrder
	if restoreErr := r.startGroup(previous); restoreErr != nil {
		return errors.Join(err, fmt.Errorf("restore previous services: %w", restoreErr), r.stop(selected))
	}
	return err
}

func (r *Runtime) startGroup(specs []Spec) error {
	for _, spec := range specs {
		node, err := r.launch(spec)
		if err != nil {
			return fmt.Errorf("start %q: %w", spec.ID, err)
		}
		r.stateMu.Lock()
		r.nodes[spec.ID] = node
		r.stateMu.Unlock()
	}
	return r.ctx.Err()
}

type startupCleanupError struct{ cause error }

func (e *startupCleanupError) Error() string {
	return "cleanup of attempted service: " + e.cause.Error()
}
func (e *startupCleanupError) Unwrap() error { return e.cause }
