package cmd

import (
	"context"
	"errors"
	"fmt"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

type execWorkspace struct {
	remote    *session.WorkspaceIdentity
	directory string
	tools     []tool.Tool
}

func headlessWorkspace(ctx context.Context, plan profile.Plan) (execWorkspace, error) {
	if plan.Choice("tools") != "tools.ssh" {
		return execWorkspace{}, nil
	}
	set, id, dir, err := openSSHWorkspace(ctx)
	return execWorkspace{remote: id, directory: dir, tools: set}, err
}

func (w execWorkspace) registry(plan profile.Plan, settings reflectconfig.Settings, cwd string) (*tool.Registry, error) {
	if w.remote == nil {
		return registryForWorkspace(plan, settings, cwd)
	}
	set, err := filterAvailableTools(w.tools, toolsFlagSet, parseToolListFromCLI(toolsFlag), parseToolListFromCLI(disallowedToolsFlag))
	if err != nil {
		return nil, err
	}
	return tool.NewRegistry(set...), nil
}

// Hold the same writer lease as interactive and protocol clients for the
// entire turn. Retain the loaded record, including the store's private revision.
func openExecRecord(cwd string, ws execWorkspace) (*session.Session, *session.LockFile, error) {
	source, dest := resumeID, sessionIDFlag
	if source == "" && !continueFlag {
		source = execSessionID
	} else if execSessionID != "" {
		dest = execSessionID
	}
	if source == "" && continueFlag {
		session.RecoverInterrupted("") // the latest session may have crashed
		prior, err := session.LoadLatestForWorkspace(cwd, ws.remote)
		if err != nil {
			return nil, nil, err
		}
		source = prior.ID
	}
	if source == "" && forkSessionFlag {
		return nil, nil, errors.New("--fork-session requires a session to resume")
	}
	if dest == "" {
		dest = fmt.Sprintf("exec-%d-%s", time.Now().UnixMilli(), randomHex(6))
	}
	if err := session.ValidateID(dest); err != nil {
		return nil, nil, err
	}
	if source == "" {
		if ws.remote != nil {
			cwd = ws.directory
		}
		record := &session.Session{ID: dest, CWD: cwd, RemoteWorkspace: ws.remote}
		if execEphemeral {
			return record, nil, nil
		}
		lease, err := session.AcquireLock(dest)
		if err != nil {
			return nil, nil, err
		}
		if _, err := session.Load(dest); !errors.Is(err, session.ErrNotFound) {
			lease.Release()
			if err == nil {
				err = fmt.Errorf("session %q already exists; use --resume", dest)
			}
			return nil, nil, err
		}
		return record, lease, nil
	}
	var lease *session.LockFile
	var err error
	if !execEphemeral {
		lease, err = lockSource(source)
		if err != nil {
			return nil, nil, err
		}
	}
	saved, err := session.Load(source)
	if err == nil {
		err = saved.CheckWorkspace(ws.remote)
	}
	if err != nil {
		lease.Release()
		return nil, nil, fmt.Errorf("resume session %s: %w", source, err)
	}
	if saved.CWD == "" {
		saved.CWD = cwd
	}
	if !forkSessionFlag {
		return saved, lease, nil
	}
	lease.Release()
	if execEphemeral {
		if dest == saved.ID {
			return nil, nil, errors.New("fork destination must differ from its source")
		}
		saved.ID = dest
		return saved, nil, nil
	}
	return session.OpenForkSnapshotAs(saved, dest)
}

// lockSource takes the lock of the session to go on with. Another Reflect may
// have it open if this one only reads it.
func lockSource(id string) (*session.LockFile, error) {
	lock, err := session.AcquireExistingLock(id)
	var open *session.SessionLockedError
	if (forkSessionFlag || noSessionPersistence) && errors.As(err, &open) {
		return nil, nil
	}
	return lock, err
}

func restoreExecRecord(sess *engine.Session, record *session.Session) error {
	if record.WorkMode != "" {
		if err := sess.SetWorkMode(engine.WorkMode(record.WorkMode)); err != nil {
			return err
		}
	}
	sess.RestoreSpendUSD(record.SpentUSD)
	sess.RestoreTokenCounts(record.PromptTokens, record.CompletionTokens, record.CacheReadTokens, record.CacheWriteTokens)
	sess.SetPersistID(record.ID)
	if len(record.Messages) == 0 && len(record.Events) == 0 {
		return nil
	}
	return sess.RestoreConversation(session.ToRuntimeMessages(record.Messages), record.Events)
}

func persistExecSession(record *session.Session, sess *engine.Session) error {
	wal := sess.Persistence().WAL()
	mark := wal.Mark()
	record.Model, record.Provider = sess.Model(), sess.Provider()
	record.WorkMode, record.SpentUSD = string(sess.WorkMode()), sess.SpentUSD()
	usage := sess.CostValue().Snapshot()
	record.PromptTokens, record.CompletionTokens = usage.PromptTokens, usage.CompletionTokens
	record.CacheReadTokens, record.CacheWriteTokens = usage.CacheReadTokens, usage.CacheWriteTokens
	if record.CWD == "" {
		record.CWD = sess.WorkingDir()
	}
	record.Messages = session.FromRuntimeMessages(sess.RawMessages())
	record.Events = sess.JournalWire()
	if err := session.Save(record); err != nil {
		return err
	}
	wal.RemoveSaved(mark)
	return nil
}
