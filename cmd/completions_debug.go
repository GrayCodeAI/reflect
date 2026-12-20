package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/spf13/cobra"
)

// completions prints a shell completion script, mirroring omp's
// "completions" (an alias over cobra's built-in completion).
var completionsCmd = &cobra.Command{
	Use:   "completions <bash|zsh|fish|powershell>",
	Short: "Print a shell completion script",
	Long: `Print a shell completion script for reflect, mirroring
"completions":

  reflect completions bash > /etc/bash_completion.d/reflect
  reflect completions zsh > "${fpath[1]}/_reflect"
  reflect completions fish | source

This is the script form of "reflect completion <shell>".`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		w := cmd.OutOrStdout()
		switch strings.ToLower(args[0]) {
		case "bash":
			return rootCmd.GenBashCompletion(w)
		case "zsh":
			return rootCmd.GenZshCompletion(w)
		case "fish":
			return rootCmd.GenFishCompletion(w, true)
		case "powershell":
			return rootCmd.GenPowerShellCompletion(w)
		default:
			return fmt.Errorf("unknown shell %q (bash, zsh, fish, powershell)", args[0])
		}
	},
}

func init() {
	rootCmd.AddCommand(completionsCmd)
}

// debug collects a report bundle (version, environment, daemon
// state, memory stats) into a directory under the state dir,
// mirroring omp's "debug" (self-contained; no running target
// process required — that signal path is daemon-internal).
var (
	debugJSON bool
	debugOut  string
)

var debugCmd = &cobra.Command{
	Use:   "debug [bundle|stats]",
	Short: "Collect a debug report bundle or memory stats",
	Long: `Collect diagnostics for the current reflect installation:

  reflect debug             write a report bundle (JSON) to the state dir
  reflect debug stats       print runtime memory stats for this process
  reflect debug --json      machine-readable bundle
  reflect debug --out <dir> bundle output directory

The bundle records version, runtime, environment, daemon state,
and memory stats. It contains no session contents or credentials.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runDebug,
}

func init() {
	debugCmd.Flags().BoolVar(&debugJSON, "json", false, "output JSON")
	debugCmd.Flags().StringVar(&debugOut, "out", "", "bundle output directory (default: state dir/reports)")
	rootCmd.AddCommand(debugCmd)
}

func runDebug(cmd *cobra.Command, args []string) error {
	if len(args) > 0 && args[0] == "stats" {
		return printDebugStats(cmd)
	}
	if len(args) > 0 && args[0] != "bundle" {
		return fmt.Errorf("unknown debug action %q (bundle, stats)", args[0])
	}
	return writeDebugBundle(cmd)
}

func debugMemoryStats() map[string]any {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return map[string]any{
		"heap_alloc_bytes":    m.HeapAlloc,
		"heap_sys_bytes":      m.HeapSys,
		"heap_idle_bytes":     m.HeapIdle,
		"heap_inuse_bytes":    m.HeapInuse,
		"heap_released_bytes": m.HeapReleased,
		"heap_objects":        m.HeapObjects,
		"stack_inuse_bytes":   m.StackInuse,
		"stack_sys_bytes":     m.StackSys,
		"total_alloc_bytes":   m.TotalAlloc,
		"mallocs":             m.Mallocs,
		"frees":               m.Frees,
		"lookups":             m.Lookups,
		"next_gc_bytes":       m.NextGC,
		"last_gc_unix":        m.LastGC,
		"pause_total_ns":      m.PauseTotalNs,
		"gc_cpu_fraction":     m.GCCPUFraction,
		"num_gc":              m.NumGC,
		"system_bytes":        m.Sys,
		"num_goroutine":       runtime.NumGoroutine(),
		"num_cpu":             runtime.NumCPU(),
		"go_version":          runtime.Version(),
		"os":                  runtime.GOOS,
		"arch":                runtime.GOARCH,
	}
}

func printDebugStats(cmd *cobra.Command) error {
	stats := debugMemoryStats()
	if debugJSON {
		out, err := json.MarshalIndent(stats, "", "  ")
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(out))
		return nil
	}
	for _, k := range []string{"heap_alloc_bytes", "heap_sys_bytes", "heap_inuse_bytes", "heap_objects", "total_alloc_bytes", "mallocs", "frees", "num_gc", "gc_cpu_fraction", "num_goroutine", "num_cpu", "go_version", "os", "arch"} {
		if v, ok := stats[k]; ok {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s: %v\n", k, v)
		}
	}
	return nil
}

func writeDebugBundle(cmd *cobra.Command) error {
	dir := debugOut
	if dir == "" {
		dir = filepath.Join(storage.StateDir(), "reports")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	bundle := map[string]any{
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"version":      reflect.Version,
		"commit":       "unknown", // build metadata is only set via ldflags in main
		"build_date":   "unknown",
		"runtime": map[string]any{
			"go_version": runtime.Version(),
			"os":         runtime.GOOS,
			"arch":       runtime.GOARCH,
			"num_cpu":    runtime.NumCPU(),
			"goroutines": runtime.NumGoroutine(),
		},
		"environment": map[string]any{
			"state_dir":  storage.StateDir(),
			"config_dir": storage.ConfigDir(),
			"cwd":        mustGetwd(),
		},
		"memory": debugMemoryStats(),
	}
	bundle["daemon"] = daemonStatusForDebug()
	data, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return err
	}
	name := fmt.Sprintf("debug-%s.json", time.Now().UTC().Format("20060102T150405Z"))
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	if debugJSON {
		out, err := json.MarshalIndent(map[string]any{"bundle": path, "dir": dir}, "", "  ")
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(out))
		return nil
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Wrote debug bundle: %s\n", path)
	return nil
}

func mustGetwd() string {
	wd, _ := os.Getwd()
	return wd
}

func daemonStatusForDebug() map[string]any {
	data, err := os.ReadFile(filepath.Join(storage.DaemonRunDir(), "daemon.json")) // #nosec G304 -- internal path
	if err != nil {
		return map[string]any{"status": "not running"}
	}
	var info struct {
		PID       int    `json:"pid"`
		Addr      string `json:"addr"`
		StartedAt string `json:"started_at"`
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return map[string]any{"status": "unknown", "error": "invalid PID file"}
	}
	return map[string]any{
		"status":     "recorded",
		"pid":        info.PID,
		"addr":       info.Addr,
		"started_at": info.StartedAt,
	}
}
