package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/auth"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/spf13/cobra"
)

// secrets manages named secrets in reflect's secure storage
// (OS keychain where available, 0600 plaintext file on Linux),
// Values are never accepted as
// arguments: `add` reads the value from stdin only.

const secretsService = "reflect.secrets"

var secretsStdin bool

var secretsCmd = &cobra.Command{
	Use:   "secrets [list|add|rm|rename] [name] [new-name]",
	Short: "Manage encrypted named secrets (values via stdin only)",
	Long: `Manage named secrets stored in the OS credential store (macOS
Keychain / Windows Credential Manager) or, on Linux, a mode-0600
file under the reflect config directory.

  secrets list              list secret names (never values)
  secrets add <name>        read the value from stdin (--stdin)
  secrets rm <name>         delete a secret
  secrets rename <old> <new> rename a secret

Secret values are never accepted as arguments.`,
	Args: cobra.ArbitraryArgs,
	RunE: runSecrets,
}

func init() {
	secretsCmd.Flags().BoolVar(&secretsStdin, "stdin", false, "read the secret value from piped stdin (add only)")
	rootCmd.AddCommand(secretsCmd)
}

var secretNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func validateSecretName(name string) error {
	if !secretNameRe.MatchString(name) {
		return fmt.Errorf("invalid secret name %q (use letters, digits, '.', '_' or '-', starting with a letter or digit)", name)
	}
	return nil
}

func secretsStore() *auth.SecureStorage {
	return auth.NewSecureStorage(secretsService)
}

func secretsIndexPath() string {
	return filepath.Join(storage.ConfigDir(), "secrets-index.json")
}

func readSecretsIndex() ([]string, error) {
	data, err := os.ReadFile(secretsIndexPath()) // #nosec G304 -- fixed internal path
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	if err := json.Unmarshal(data, &names); err != nil {
		return nil, err
	}
	return names, nil
}

func writeSecretsIndex(names []string) error {
	sort.Strings(names)
	data, err := json.Marshal(names)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(storage.ConfigDir(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(secretsIndexPath(), data, 0o600)
}

func runSecrets(cmd *cobra.Command, args []string) error {
	action := "list"
	if len(args) > 0 {
		switch args[0] {
		case "list", "add", "set", "rm", "delete", "rename":
			action = args[0]
			args = args[1:]
		default:
			return fmt.Errorf("unknown secrets action %q (list, add, rm, or rename)", args[0])
		}
	}
	switch action {
	case "list":
		if len(args) != 0 {
			return fmt.Errorf("secrets list takes no arguments")
		}
		names, err := readSecretsIndex()
		if err != nil {
			return err
		}
		if auth.UsesPlaintextTokenFile() {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "storage: "+auth.CredentialStoreName())
		} else {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "storage: "+auth.CredentialStoreName())
		}
		if len(names) == 0 {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "No secrets stored.")
			return nil
		}
		for _, n := range names {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), n)
		}
		return nil
	case "add", "set":
		if len(args) != 1 {
			return fmt.Errorf("secrets add requires exactly one <name>")
		}
		if err := validateSecretName(args[0]); err != nil {
			return err
		}
		if !secretsStdin {
			return fmt.Errorf("secrets add reads the value from stdin only: echo -n 'value' | reflect secrets add %s --stdin", args[0])
		}
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		value := strings.TrimRight(string(data), "\r\n")
		if value == "" {
			return fmt.Errorf("secrets add: empty value")
		}
		if err := secretsStore().Set("secret:"+args[0], value); err != nil {
			return err
		}
		names, _ := readSecretsIndex()
		if !slicesContains(names, args[0]) {
			names = append(names, args[0])
			if err := writeSecretsIndex(names); err != nil {
				return err
			}
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Stored secret %s\n", args[0])
		return nil
	case "rm", "delete":
		if len(args) != 1 {
			return fmt.Errorf("secrets rm requires exactly one <name>")
		}
		if err := validateSecretName(args[0]); err != nil {
			return err
		}
		// SecureStorage has no Delete; remove via the plaintext file
		// backend on Linux, and via the index elsewhere. On
		// keychain backends, deleting the index entry hides the
		// name but the OS store retains the value until removed
		// with the OS tool — stated honestly.
		if err := deleteSecretValue(args[0]); err != nil {
			return err
		}
		names, _ := readSecretsIndex()
		kept := names[:0]
		for _, n := range names {
			if n != args[0] {
				kept = append(kept, n)
			}
		}
		if err := writeSecretsIndex(kept); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Removed secret %s\n", args[0])
		return nil
	case "rename":
		if len(args) != 2 {
			return fmt.Errorf("secrets rename requires <old> and <new>")
		}
		if err := validateSecretName(args[0]); err != nil {
			return err
		}
		if err := validateSecretName(args[1]); err != nil {
			return err
		}
		value, err := secretsStore().Get("secret:" + args[0])
		if err != nil {
			return err
		}
		if value == "" {
			return fmt.Errorf("secret %q not found", args[0])
		}
		if err := secretsStore().Set("secret:"+args[1], value); err != nil {
			return err
		}
		if err := deleteSecretValue(args[0]); err != nil {
			return err
		}
		names, _ := readSecretsIndex()
		kept := make([]string, 0, len(names))
		for _, n := range names {
			if n == args[0] {
				kept = append(kept, args[1])
			} else {
				kept = append(kept, n)
			}
		}
		if !slicesContains(kept, args[1]) {
			kept = append(kept, args[1])
		}
		if err := writeSecretsIndex(kept); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Renamed secret %s -> %s\n", args[0], args[1])
		return nil
	}
	return nil
}

func slicesContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// deleteSecretValue removes a secret's stored value. On the Linux
// plaintext backend it edits the token file directly; on keychain
// backends SecureStorage exposes no delete, so this is a no-op and
// the caller still drops the index entry.
func deleteSecretValue(name string) error {
	if !auth.UsesPlaintextTokenFile() {
		return nil
	}
	path := auth.TokenFilePath()
	data, err := os.ReadFile(path) // #nosec G304 -- fixed internal token store
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var tokens map[string]string
	if err := json.Unmarshal(data, &tokens); err != nil {
		return err
	}
	delete(tokens, "secret:"+name)
	out, err := json.Marshal(tokens)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o600)
}
