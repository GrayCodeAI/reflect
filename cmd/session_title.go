package cmd

import (
	"fmt"
	"io"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/observability/logger"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/spf13/cobra"
)

func init() {
	sessionsCmd.AddCommand(&cobra.Command{Use: "title SESSION_ID", Short: "Generate and save a title with the active harness title provider", Args: cobra.ExactArgs(1), RunE: runSessionTitle})
}

func runSessionTitle(cmd *cobra.Command, args []string) error {
	id := args[0]
	lock, err := session.AcquireLock(id)
	if err != nil {
		return err
	}
	defer lock.Release()
	stored, err := session.Load(id)
	if err != nil {
		return err
	}
	if err := stored.CheckWorkspace(nil); err != nil {
		return err
	}
	// Generate metadata in the operator's selected workspace, using the recorded
	// conversation as input. Opening an old transcript must not run its project hooks.
	newSession := newConfiguredReflectSessionFactory(reflectconfig.LoadSettings(), logger.New(io.Discard, logger.Error))
	sess, err := newSession("", "Summarize the supplied conversation.", "")
	if err != nil {
		return err
	}
	if err := sess.RestoreConversation(session.ToRuntimeMessages(stored.Messages), stored.Events); err != nil {
		return err
	}
	title, err := sess.GenerateTitle(cmd.Context())
	if err != nil {
		return err
	}
	stored.Name = title
	// A transient journal may deliberately export no events. A metadata
	// operation must preserve the transcript's previously committed spine.
	if events := sess.JournalWire(); len(events) != 0 {
		stored.Events = events
	}
	if err := session.Save(stored); err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), title)
	return err
}
