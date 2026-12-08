package engine

// AutoCommitter automatically commits changes after every successful edit.
// Never lose work — every change is a git commit you can undo.
type AutoCommitter struct {
	Enabled bool
	RepoDir string
}
