package cmd

import (
	tea "charm.land/bubbletea/v2"
)

// snapshotSubcommand implements the /snapshot slash command.
// It delegates to the existing chatModel.handleSnapshot helper
// in snapshot_cmd.go, which supports `list`, `restore <hash>`,
// and `diff <hash>` sub-commands.
type snapshotSubcommand struct{}

func (s *snapshotSubcommand) Name() string { return "snapshot" }
func (s *snapshotSubcommand) Aliases() []string {
	return nil
}

func (s *snapshotSubcommand) Description() string {
	return "create, compare and restore file snapshots"
}

func (s *snapshotSubcommand) Usage() string {
	return "/snapshot [create [label]|list|restore <hash>|diff <hash>]"
}

func (s *snapshotSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	return m.handleSnapshot(text)
}

func init() {
	subcommandRegistry.Register(&snapshotSubcommand{})
}
