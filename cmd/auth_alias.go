package cmd

import (
	"context"
	"encoding/json"
	"fmt"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/spf13/cobra"
)

// auth and token are the credential status surfaces.
// Relay owns credentials and exposes only status (configured,
// masked prefix, env var) — never raw values — so `auth` reports
// status per provider and `token` prints the masked status.
// `auth export` is deliberately not implemented: relay has no
// raw-credential read API, and exporting keys would require
// bypassing the keychain.

var (
	authJSON  bool
	tokenJSON bool
)

var authCmd = &cobra.Command{
	Use:   "auth [provider]",
	Short: "Show credential status for providers (values are never printed)",
	Long: `Show credential status for one provider or all providers,
(status only; raw keys are never
exposed — relay does not provide a read API for them).

  reflect auth              status for every provider
  reflect auth anthropic    status for one provider
  reflect auth --json      machine-readable status`,
	Args: cobra.MaximumNArgs(1),
	RunE: runAuth,
}

func init() {
	authCmd.Flags().BoolVar(&authJSON, "json", false, "output JSON")
	rootCmd.AddCommand(authCmd)
}

var tokenCmd = &cobra.Command{
	Use:   "token <provider>",
	Short: "Show masked credential status for a provider (never the raw key)",
	Long: `Show the masked credential status for a provider, mirroring
The raw API key or OAuth token is never printed:
relay's credential store exposes only a masked prefix.`,
	Args: cobra.ExactArgs(1),
	RunE: runToken,
}

func init() {
	tokenCmd.Flags().BoolVar(&tokenJSON, "json", false, "output JSON")
	rootCmd.AddCommand(tokenCmd)
}

func newAuthGateway() (*gateway.Gateway, error) {
	return reflectconfig.NewRelayEngineForSettings(reflectconfig.LoadSettings())
}

func runAuth(cmd *cobra.Command, args []string) error {
	gw, err := newAuthGateway()
	if err != nil {
		return err
	}
	ctx := context.Background()
	if len(args) > 0 {
		status, err := gw.CredentialStatus(ctx, args[0])
		if err != nil {
			return fmt.Errorf("auth: %w", err)
		}
		return printAuthStatus(cmd, []authStatusRow{{Provider: args[0], Status: status}})
	}
	providers := gw.CredentialProviders(ctx)
	if len(providers) == 0 {
		for _, id := range reflectconfig.AllSetupGateways() {
			providers = append(providers, gateway.CredentialProvider{
				ProviderID: id, EnvVar: reflectconfig.SetupGatewayCredentialEnv(id),
				DisplayName: id, RequiresKey: true,
			})
		}
	}
	rows := make([]authStatusRow, 0, len(providers))
	for _, p := range providers {
		status, err := gw.CredentialStatus(ctx, p.ProviderID)
		if err != nil {
			status = gateway.CredentialStatus{Configured: false}
		}
		rows = append(rows, authStatusRow{
			Provider: p.ProviderID, EnvVar: p.EnvVar, Display: p.DisplayName, Status: status,
		})
	}
	return printAuthStatus(cmd, rows)
}

type authStatusRow struct {
	Provider string                   `json:"provider"`
	EnvVar   string                   `json:"env_var,omitempty"`
	Display  string                   `json:"display,omitempty"`
	Status   gateway.CredentialStatus `json:"status"`
}

func printAuthStatus(cmd *cobra.Command, rows []authStatusRow) error {
	if authJSON {
		out, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(out))
		return nil
	}
	for _, r := range rows {
		state := "not configured"
		if r.Status.Configured {
			state = "configured"
			if r.Status.Masked != "" {
				state += " (" + r.Status.Masked + ")"
			}
		}
		env := r.EnvVar
		if env == "" {
			env = r.Status.EnvironmentVariable
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%-20s %-20s %s\n", r.Provider, state, env)
	}
	return nil
}

func runToken(cmd *cobra.Command, args []string) error {
	gw, err := newAuthGateway()
	if err != nil {
		return err
	}
	status, err := gw.CredentialStatus(context.Background(), args[0])
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	if tokenJSON {
		out, err := json.MarshalIndent(status, "", "  ")
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(out))
		return nil
	}
	if !status.Configured {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s: not configured\n", args[0])
		return nil
	}
	if status.Masked != "" {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", args[0], status.Masked)
		return nil
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s: configured (masked value unavailable)\n", args[0])
	return nil
}
