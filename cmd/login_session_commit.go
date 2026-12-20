package cmd

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/spf13/cobra"
)

// login stores a provider API key read from stdin, mirroring
// API-key path only; interactive OAuth device flows
// are provider-specific and handled by /config in the TUI).
var loginJSON bool

var loginCmd = &cobra.Command{
	Use:   "login [provider]",
	Short: "Store a provider API key (read from stdin)",
	Long: `Store a provider API key in the OS credential store via relay,
API-key path; OAuth device flows are
provider-specific and use /config in the TUI).

  echo -n "$ANTHROPIC_API_KEY" | reflect login anthropic
  printf '%s' "$KEY" | reflect login --stdin

With no provider, the provider is inferred from the key format
when possible; otherwise the command lists providers.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runLogin,
}

func init() {
	loginCmd.Flags().BoolVar(&loginJSON, "json", false, "output JSON")
	rootCmd.AddCommand(loginCmd)
}

func runLogin(cmd *cobra.Command, args []string) error {
	if isStdinTerminal() {
		return fmt.Errorf("login: read the key from stdin only (e.g. echo -n \"$KEY\" | reflect login <provider>)")
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return fmt.Errorf("login: empty key on stdin")
	}
	ctx := context.Background()
	if len(args) > 0 {
		provider := args[0]
		envKey := reflectconfig.SetupGatewayCredentialEnv(provider)
		if envKey == "" {
			if err := reflectconfig.SaveCredential(ctx, reflectconfig.CredentialInference{ProviderID: provider, EnvVar: "", DisplayName: provider}, key); err != nil {
				return err
			}
		} else if err := reflectconfig.PersistAPIKey(ctx, envKey, key); err != nil {
			return err
		}
		if loginJSON {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "{\"provider\":%q,\"stored\":true}\n", provider)
			return nil
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Stored credential for %s in %s\n", provider, reflectconfig.CredentialStoreName())
		return nil
	}
	// No provider: resolve from the key format.
	resolution := resolveKeyProvider(ctx, key)
	if resolution.ProviderID == "" {
		return fmt.Errorf("login: cannot infer provider from key; pass one explicitly (e.g. reflect login anthropic)")
	}
	if err := reflectconfig.SaveCredential(ctx, resolution, key); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Stored credential for %s in %s\n", resolution.ProviderID, reflectconfig.CredentialStoreName())
	return nil
}

func resolveKeyProvider(ctx context.Context, key string) reflectconfig.CredentialInference {
	gw, err := reflectconfig.NewRelayEngineForSettings(reflectconfig.LoadSettings())
	if err != nil {
		return reflectconfig.CredentialInference{}
	}
	res := gw.ResolveCredential(ctx, key)
	if !res.FormatOK || len(res.Providers) == 0 {
		return reflectconfig.CredentialInference{}
	}
	p := res.Providers[0]
	return reflectconfig.CredentialInference{
		ProviderID: p.ProviderID, DeploymentID: p.DeploymentID,
		EnvVar: p.EnvVar, DisplayName: p.DisplayName,
	}
}

// session packs/unpacks portable session archives:
// "session". pack uses session.ExportSessionZIP; unpack writes the
// archived session.jsonl into the target session directory and
// prints the resulting path.
var (
	sessionCwd    string
	sessionRedact bool
)

var sessionCmd = &cobra.Command{
	Use:   "session <pack|unpack|import-claude> ...",
	Short: "Pack, unpack, or import sessions",
	Long: `Transfer sessions between machines:

  reflect session pack <session-id> <out.zip>
  reflect session unpack <archive.zip> --cwd <dir>
  reflect session import-claude <transcript.jsonl> --cwd <dir>

pack writes a self-contained ZIP (session.jsonl + session.md +
subagents). unpack restores the session into the target
directory's session store and prints its path.`,
	Args: cobra.MinimumNArgs(1),
	RunE: runSessionCmd,
}

func init() {
	sessionCmd.Flags().StringVar(&sessionCwd, "cwd", "", "target project directory (unpack, import-claude)")
	sessionCmd.Flags().BoolVar(&sessionRedact, "redact", true, "redact secrets in packed archives")
	rootCmd.AddCommand(sessionCmd)
}

func runSessionCmd(cmd *cobra.Command, args []string) error {
	switch args[0] {
	case "pack":
		if len(args) != 3 {
			return fmt.Errorf("usage: reflect session pack <session-id> <out.zip>")
		}
		s, err := session.Load(args[1])
		if err != nil {
			return fmt.Errorf("session pack: %w", err)
		}
		data, err := session.ExportSessionZIP(s, session.ExportZIPOptions{
			RedactSecrets: sessionRedact, IncludeSubagents: true,
		})
		if err != nil {
			return err
		}
		if err := os.WriteFile(args[2], data, 0o600); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Packed session %s -> %s (%d bytes)\n", s.ID, args[2], len(data))
		return nil
	case "unpack":
		if len(args) != 2 {
			return fmt.Errorf("usage: reflect session unpack <archive.zip> --cwd <dir>")
		}
		return sessionUnpack(cmd, args[1])
	case "import-claude":
		if len(args) != 2 {
			return fmt.Errorf("usage: reflect session import-claude <transcript.jsonl> --cwd <dir>")
		}
		return sessionImportClaude(cmd, args[1])
	default:
		return fmt.Errorf("unknown session action %q (pack, unpack, import-claude)", args[0])
	}
}

func sessionUnpack(cmd *cobra.Command, archivePath string) error {
	// Read session.jsonl out of the ZIP and stage it as a temp
	// session file, then let the session store load it.
	data, err := readZipEntry(archivePath, "session.jsonl")
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return fmt.Errorf("unpack: %s has no session.jsonl", archivePath)
	}
	id, err := sessionIDFromJSONL(data)
	if err != nil {
		return fmt.Errorf("unpack: %w", err)
	}
	dir := sessionTargetDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), path)
	return nil
}

func sessionImportClaude(cmd *cobra.Command, path string) error {
	data, err := os.ReadFile(path) // #nosec G304 -- user-supplied path
	if err != nil {
		return err
	}
	exp, err := session.ImportFromClaude(string(data))
	if err != nil {
		return err
	}
	dir := sessionTargetDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	outPath := filepath.Join(dir, exp.ID+".json")
	out, err := json.Marshal(exp)
	if err != nil {
		return err
	}
	if err := os.WriteFile(outPath, out, 0o600); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), outPath)
	return nil
}

func sessionTargetDir() string {
	if sessionCwd != "" {
		return filepath.Join(storage.ProjectStateDir(sessionCwd), "sessions")
	}
	return storage.SessionsDir()
}

func sessionIDFromJSONL(data []byte) (string, error) {
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	if !sc.Scan() {
		return "", fmt.Errorf("empty archive")
	}
	var meta struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(sc.Text()), &meta); err != nil {
		return "", err
	}
	if meta.ID == "" {
		return "", fmt.Errorf("archive session has no id")
	}
	return meta.ID, nil
}

var (
	commitPush, commitDryRun, commitNoChangelog bool
	commitContext, commitModel                  string
)

var commitCmd = &cobra.Command{
	Use:   "commit",
	Short: "Generate a commit message and commit staged changes",
	Long: `Generate a Conventional Commits message from the staged diff
and commit it. With --dry-run the
message is printed without committing.

  reflect commit
  reflect commit --dry-run
  reflect commit --push
  reflect commit -c "context for the message generator"`,
	Args: cobra.NoArgs,
	RunE: runCommitCmd,
}

func init() {
	commitCmd.Flags().BoolVar(&commitPush, "push", false, "push after committing")
	commitCmd.Flags().BoolVar(&commitDryRun, "dry-run", false, "preview without committing")
	commitCmd.Flags().BoolVar(&commitNoChangelog, "no-changelog", false, "skip changelog updates (accepted; changelog untouched)")
	commitCmd.Flags().StringVarP(&commitContext, "context", "c", "", "additional context for the message generator")
	commitCmd.Flags().StringVarP(&commitModel, "model", "m", "", "override model selection (accepted; local generator is model-free)")
	rootCmd.AddCommand(commitCmd)
}

func runCommitCmd(cmd *cobra.Command, _ []string) error {
	if !tool.IsGitRepo() {
		return fmt.Errorf("not a git repository")
	}
	diff, err := gitDiffStaged()
	if err != nil {
		return err
	}
	if strings.TrimSpace(diff) == "" {
		return fmt.Errorf("nothing staged; stage changes with git add first")
	}
	msg, err := tool.GenerateCommitMessage(cmd.Context(), diff, commitContext)
	if err != nil {
		return fmt.Errorf("generate commit message: %w", err)
	}
	if commitDryRun {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), msg)
		return nil
	}
	if err := tool.CommitStaged(cmd.Context(), msg, nil); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Committed: %s\n", msg)
	if commitPush {
		push := exec.CommandContext(cmd.Context(), "git", "push") // #nosec G204 -- fixed git subcommand
		push.Stdout = cmd.OutOrStdout()
		push.Stderr = cmd.ErrOrStderr()
		if err := push.Run(); err != nil {
			return fmt.Errorf("git push: %w", err)
		}
	}
	return nil
}

func gitDiffStaged() (string, error) {
	out, err := exec.CommandContext(context.Background(), "git", "diff", "--cached").Output() // #nosec G204 -- fixed git subcommand
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func readZipEntry(archivePath, name string) ([]byte, error) {
	r, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	for _, f := range r.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer func() { _ = rc.Close() }()
			return io.ReadAll(rc)
		}
	}
	return nil, fmt.Errorf("entry %q not found in %s", name, archivePath)
}
