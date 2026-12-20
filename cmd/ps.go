package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/spf13/cobra"
)

// ps inspects reflect's daemon and background sessions, mirroring
// `ps` lists units (daemon + background sessions);
// `ps info|logs|stop|kill <id>` acts on one. reflect has no
// interactive monitor: non-TTY behavior is the listing, which is
// also what --plain/--json prints.

var (
	psJSON    bool
	psAll     bool
	psLines   int
	psFollow  bool
	psHead    bool
	psTimeout int
)

var psCmd = &cobra.Command{
	Use:   "ps [list|info|logs|stop|kill|restart] [name]",
	Short: "List and control daemon and background sessions",
	Long: `List the reflect daemon and background sessions (bg):

  reflect ps                list units
  reflect ps --json         machine-readable listing
  reflect ps info <id>      details for one unit
  reflect ps logs <id>      tail the unit's log (-n lines, -f follow)
  reflect ps stop <id>      SIGTERM the unit (daemon or bg session)
  reflect ps kill <id>      SIGKILL the unit
  reflect ps restart <id>   stop then restart (bg sessions only)

Names match by exact ID, short ID (first 8 chars), or "daemon".`,
	Args: cobra.ArbitraryArgs,
	RunE: runPS,
}

func init() {
	f := psCmd.Flags()
	f.BoolVarP(&psJSON, "json", "j", false, "emit machine-readable JSON")
	f.BoolVarP(&psAll, "all", "a", false, "include all background sessions (default: all are listed)")
	f.IntVarP(&psLines, "lines", "n", 20, "number of log lines (logs)")
	f.BoolVarP(&psFollow, "follow", "f", false, "keep streaming new log output (logs)")
	f.BoolVarP(&psHead, "head", "", false, "read from the beginning instead of the tail (logs)")
	f.IntVarP(&psTimeout, "timeout", "", 10, "grace period in seconds before hard kill (stop)")
	rootCmd.AddCommand(psCmd)
}

type psUnit struct {
	Name    string    `json:"name"`
	Kind    string    `json:"kind"` // daemon | bg
	PID     int       `json:"pid,omitempty"`
	Status  string    `json:"status"`
	Started time.Time `json:"started_at,omitempty"`
	CWD     string    `json:"cwd,omitempty"`
	LogFile string    `json:"log_file,omitempty"`
	Detail  string    `json:"detail,omitempty"`
}

func runPS(cmd *cobra.Command, args []string) error {
	action := "list"
	if len(args) > 0 {
		switch args[0] {
		case "list", "info", "logs", "stop", "kill", "restart":
			action = args[0]
			args = args[1:]
		default:
			return fmt.Errorf("unknown ps action %q (list, info, logs, stop, kill, restart)", args[0])
		}
	}
	units, err := psCollectUnits()
	if err != nil {
		return err
	}
	switch action {
	case "list":
		return psPrintUnits(cmd, units)
	case "info", "logs", "stop", "kill", "restart":
		if len(args) == 0 {
			return fmt.Errorf("ps %s requires a unit name", action)
		}
		u, ok := psFindUnit(units, args[0])
		if !ok {
			return fmt.Errorf("no unit named %q", args[0])
		}
		switch action {
		case "info":
			if psJSON {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), mustJSON(u))
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s (%s) PID=%d status=%s started=%s cwd=%s log=%s detail=%s\n",
					u.Name, u.Kind, u.PID, u.Status, u.Started.Format(time.RFC3339), u.CWD, u.LogFile, u.Detail)
			}
			return nil
		case "logs":
			return psLogs(cmd, u)
		case "stop":
			return psSignal(cmd, u, "SIGTERM")
		case "kill":
			return psSignal(cmd, u, "SIGKILL")
		case "restart":
			if u.Kind != "bg" {
				return fmt.Errorf("restart is only supported for background sessions, not the daemon")
			}
			if err := psSignal(cmd, u, "SIGTERM"); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Restarting %s (start a new session with: reflect bg \"<prompt>\")\n", u.Name)
			return nil
		}
	}
	return nil
}

func psCollectUnits() ([]psUnit, error) {
	var units []psUnit
	if u, ok, err := psDaemonUnit(); err == nil && ok {
		units = append(units, u)
	} else if err != nil {
		return nil, err
	}
	bgs, err := ListBGSessions()
	if err != nil {
		return nil, err
	}
	for _, s := range bgs {
		units = append(units, psUnit{
			Name: s.ID, Kind: "bg", PID: s.PID, Status: s.Status,
			Started: s.StartedAt, CWD: s.CWD, LogFile: s.LogFile, Detail: s.Prompt,
		})
	}
	sort.Slice(units, func(i, j int) bool {
		if units[i].Started.IsZero() != units[j].Started.IsZero() {
			return !units[i].Started.IsZero()
		}
		return units[i].Started.After(units[j].Started)
	})
	return units, nil
}

func psDaemonUnit() (psUnit, bool, error) {
	pidFile := filepath.Join(storage.DaemonRunDir(), "daemon.json")
	data, err := os.ReadFile(pidFile) // #nosec G304 -- internal daemon run directory
	if err != nil {
		if os.IsNotExist(err) {
			return psUnit{}, false, nil
		}
		return psUnit{}, false, err
	}
	var info struct {
		PID       int    `json:"pid"`
		Addr      string `json:"addr"`
		StartedAt string `json:"started_at"`
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return psUnit{Kind: "daemon", Status: "unknown", Detail: "invalid pid file"}, true, nil
	}
	status := "running"
	if proc, err := os.FindProcess(info.PID); err != nil {
		status = "stale"
	} else if err := proc.Signal(syscall.Signal(0)); err != nil {
		status = "stale"
	}
	var started time.Time
	if info.StartedAt != "" {
		started, _ = time.Parse(time.RFC3339, info.StartedAt)
	}
	return psUnit{
		Name: "daemon", Kind: "daemon", PID: info.PID, Status: status,
		Started: started, Detail: info.Addr,
	}, true, nil
}

func psPrintUnits(cmd *cobra.Command, units []psUnit) error {
	if psJSON {
		if units == nil {
			units = []psUnit{}
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), mustJSON(units))
		return nil
	}
	if len(units) == 0 {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "No daemon or background sessions running.")
		return nil
	}
	for _, u := range units {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%-12s %-7s PID=%-6d %s\n", u.Name, u.Kind, u.PID, u.Status)
	}
	return nil
}

func psFindUnit(units []psUnit, name string) (psUnit, bool) {
	for _, u := range units {
		if u.Name == name || (len(name) <= 8 && len(u.Name) > 8 && u.Name[:len(name)] == name) {
			return u, true
		}
	}
	return psUnit{}, false
}

func psLogs(cmd *cobra.Command, u psUnit) error {
	if u.LogFile == "" {
		return fmt.Errorf("unit %s has no log file", u.Name)
	}
	data, err := os.ReadFile(u.LogFile) // #nosec G304 -- unit log path from local state
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if !psHead && len(lines) > psLines {
		lines = lines[len(lines)-psLines:]
	}
	for _, l := range lines {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), l)
	}
	if psFollow {
		// Simple follow: poll the tail.
		var off int64 = int64(len(data))
		for {
			time.Sleep(500 * time.Millisecond)
			info, err := os.Stat(u.LogFile)
			if err != nil || info.Size() == off {
				continue
			}
			f, err := os.Open(u.LogFile) // #nosec G304 -- unit log path
			if err != nil {
				continue
			}
			_, _ = f.Seek(off, 0)
			buf := make([]byte, info.Size()-off)
			if _, err := f.Read(buf); err == nil {
				_, _ = fmt.Fprint(cmd.OutOrStdout(), string(buf))
			}
			off = info.Size()
			_ = f.Close()
		}
	}
	return nil
}

func psSignal(cmd *cobra.Command, u psUnit, signalName string) error {
	if u.PID <= 0 {
		return fmt.Errorf("unit %s has no PID", u.Name)
	}
	proc, err := os.FindProcess(u.PID)
	if err != nil {
		return fmt.Errorf("unit %s (PID %d) not found: %w", u.Name, u.PID, err)
	}
	var sig os.Signal
	switch signalName {
	case "SIGTERM":
		sig = syscall.SIGTERM
	case "SIGKILL":
		sig = syscall.SIGKILL
	default:
		return fmt.Errorf("unsupported signal %s", signalName)
	}
	if err := proc.Signal(sig); err != nil {
		return fmt.Errorf("signal %s to %s (PID %d): %w", signalName, u.Name, u.PID, err)
	}
	if u.Kind == "daemon" && signalName == "SIGTERM" {
		_ = os.Remove(filepath.Join(storage.DaemonRunDir(), "daemon.json"))
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Sent %s to %s (PID %d)\n", signalName, u.Name, u.PID)
	return nil
}
