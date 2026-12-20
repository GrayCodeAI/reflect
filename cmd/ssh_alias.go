package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/spf13/cobra"
)

// ssh manages SSH host configurations in a reflect-owned JSON
// store under the config directory. It
// does not edit ~/.ssh/config (other tools own that file); the
// stored hosts are usable as REFLECT_SSH_HOST values.

type sshHost struct {
	Name        string `json:"name"`
	Host        string `json:"host,omitempty"`
	User        string `json:"user,omitempty"`
	Port        int    `json:"port,omitempty"`
	IdentityKey string `json:"identity_key,omitempty"`
	Description string `json:"description,omitempty"`
	Scope       string `json:"scope,omitempty"`
}

var (
	sshJSON     bool
	sshHostFlag string
	sshUser     string
	sshPort     int
	sshKey      string
	sshDesc     string
	sshScope    string
)

var sshCmd = &cobra.Command{
	Use:   "ssh [list|add|remove] [name]",
	Short: "Manage SSH host configurations",
	Long: `Manage SSH host configurations:

  reflect ssh                 list hosts
  reflect ssh add <name> --host <addr> --user <user> --port 22 --key <path>
  reflect ssh remove <name>
  reflect ssh --json          machine-readable list

Hosts are stored in reflect's config directory
(ssh-hosts.json) and can be used as REFLECT_SSH_HOST values.`,
	Args: cobra.ArbitraryArgs,
	RunE: runSSH,
}

func init() {
	sshCmd.Flags().BoolVar(&sshJSON, "json", false, "output JSON")
	sshCmd.Flags().StringVar(&sshHostFlag, "host", "", "host address")
	sshCmd.Flags().StringVar(&sshUser, "user", "", "username")
	sshCmd.Flags().IntVar(&sshPort, "port", 0, "port number")
	sshCmd.Flags().StringVar(&sshKey, "key", "", "identity key path")
	sshCmd.Flags().StringVar(&sshDesc, "desc", "", "host description")
	sshCmd.Flags().StringVar(&sshScope, "scope", "", "config scope (project|user)")
	rootCmd.AddCommand(sshCmd)
}

func sshHostsPath() string {
	return filepath.Join(storage.ConfigDir(), "ssh-hosts.json")
}

func loadSSHHosts() ([]sshHost, error) {
	data, err := os.ReadFile(sshHostsPath()) // #nosec G304 -- fixed internal path
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var hosts []sshHost
	if err := json.Unmarshal(data, &hosts); err != nil {
		return nil, err
	}
	return hosts, nil
}

func saveSSHHosts(hosts []sshHost) error {
	data, err := json.MarshalIndent(hosts, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(storage.ConfigDir(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(sshHostsPath(), data, 0o600)
}

func runSSH(cmd *cobra.Command, args []string) error {
	action := "list"
	if len(args) > 0 {
		switch args[0] {
		case "list", "add", "remove":
			action = args[0]
			args = args[1:]
		default:
			return fmt.Errorf("unknown ssh action %q (list, add, remove)", args[0])
		}
	}
	switch action {
	case "list":
		hosts, err := loadSSHHosts()
		if err != nil {
			return err
		}
		if sshJSON {
			if hosts == nil {
				hosts = []sshHost{}
			}
			out, err := json.MarshalIndent(hosts, "", "  ")
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(out))
			return nil
		}
		if len(hosts) == 0 {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "No SSH hosts configured.")
			return nil
		}
		for _, h := range hosts {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%-16s %s@%s:%d\n", h.Name, h.User, h.Host, sshPortOr(h.Port))
		}
		return nil
	case "add":
		if len(args) != 1 {
			return fmt.Errorf("ssh add requires exactly one <name>")
		}
		host := sshHost{Name: args[0], Host: sshHostFlag, User: sshUser, Port: sshPort, IdentityKey: sshKey, Description: sshDesc, Scope: sshScope}
		if host.Name == "" || host.Host == "" {
			return fmt.Errorf("ssh add requires --host")
		}
		hosts, err := loadSSHHosts()
		if err != nil {
			return err
		}
		for i, h := range hosts {
			if h.Name == host.Name {
				hosts[i] = host
				if err := saveSSHHosts(hosts); err != nil {
					return err
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Updated SSH host %s\n", host.Name)
				return nil
			}
		}
		hosts = append(hosts, host)
		if err := saveSSHHosts(hosts); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added SSH host %s (%s@%s)\n", host.Name, host.User, host.Host)
		return nil
	case "remove":
		if len(args) != 1 {
			return fmt.Errorf("ssh remove requires exactly one <name>")
		}
		hosts, err := loadSSHHosts()
		if err != nil {
			return err
		}
		kept := hosts[:0]
		found := false
		for _, h := range hosts {
			if h.Name == args[0] {
				found = true
				continue
			}
			kept = append(kept, h)
		}
		if !found {
			return fmt.Errorf("no SSH host named %q", args[0])
		}
		if err := saveSSHHosts(kept); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Removed SSH host %s\n", args[0])
		return nil
	}
	return nil
}

func sshPortOr(p int) int {
	if p == 0 {
		return 22
	}
	return p
}
