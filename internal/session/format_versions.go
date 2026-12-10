package session

// SupportedFormatVersions lists the JSONL session format versions this
// build can read natively. Version 0 is the historical meta+messages
// shape; version 1 adds the append-only event spine (SessionFormatVersion).
func SupportedFormatVersions() []int {
	out := make([]int, 0, SessionFormatVersion+1)
	for v := 0; v <= SessionFormatVersion; v++ {
		out = append(out, v)
	}
	return out
}

// MigratePath returns the ordered adjacent steps needed to migrate a
// session from format version `from` to `to`, or false when no stepwise
// path exists within [0, SessionFormatVersion]. Migrations are adjacent
// by construction (G08): a future v2 must add a 1→2 step here rather than
// jumping 0→2, so every intermediate shape stays loadable and testable.
// from == to yields an empty path. Downgrades are not supported.
func MigratePath(from, to int) ([]int, bool) {
	if from < 0 || to < from || to > SessionFormatVersion {
		return nil, false
	}
	steps := make([]int, 0, to-from)
	for v := from; v < to; v++ {
		steps = append(steps, v+1)
	}
	return steps, true
}
