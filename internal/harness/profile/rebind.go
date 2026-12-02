package profile

import (
	"fmt"
	"slices"
)

// WithServiceFrom updates exactly one existing service row with its binding
// from another validated plan. Other edits in that plan remain pending.
func (p Plan) WithServiceFrom(id string, next Plan) (Plan, error) {
	i, present := p.index[id]
	j, updated := next.index[id]
	if !present || !updated || p.rows[i].Kind != "service" || next.rows[j].Kind != "service" ||
		!p.rows[i].Enabled || !next.rows[j].Enabled {
		return Plan{}, fmt.Errorf("service %q must be enabled in both the mounted and current profiles", id)
	}
	p.rows = slices.Clone(p.rows)
	p.rows[i] = next.rows[j]
	return p, nil
}
