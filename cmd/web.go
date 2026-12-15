package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/GrayCodeAI/reflect/internal/attachment"
	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/daemon"
	"github.com/GrayCodeAI/reflect/internal/mockup"
	"github.com/GrayCodeAI/reflect/internal/netutil"
	"github.com/GrayCodeAI/reflect/internal/observability/logger"
	"github.com/GrayCodeAI/reflect/internal/securitylog"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/spf13/cobra"
)

var webCmd = &cobra.Command{
	Use:   "web",
	Short: "Chat with Reflect in a local browser",
	Long:  "Start a loopback chat server with the active harness profile. Open saved sessions or start a new conversation in this workspace.",
	Args:  cobra.NoArgs,
	RunE:  runWeb,
}

func init() {
	// Share the same flag values and Changed bits when invoked directly or
	// through a profile's app.web root application.
	for _, name := range []string{"tools", "allowed-tools", "disallowed-tools"} {
		webCmd.Flags().AddFlag(rootCmd.Flags().Lookup(name))
	}
	webCmd.Flags().IntP("port", "p", 0, "Local port (0 selects an available port)")
	webCmd.Flags().Bool("open", false, "Open and pair the default browser automatically")
	webCmd.Flags().Bool("desktop", false, "Open a dedicated Chrome, Chromium or Edge app window")
	webCmd.MarkFlagsMutuallyExclusive("open", "desktop")
}

func runWeb(cmd *cobra.Command, _ []string) (runErr error) {
	toolsFlagSet = cmd.Flags().Changed("tools")
	port, _ := cmd.Flags().GetInt("port")
	if port < 0 || port > 65535 {
		return fmt.Errorf("port must be between 0 and 65535")
	}
	var desktop string
	if requested, _ := cmd.Flags().GetBool("desktop"); requested {
		var err error
		desktop, err = desktopBrowser()
		if err != nil {
			return err
		}
	}
	apiKey, err := generateDaemonAPIKey()
	if err != nil {
		return err
	}
	pairCode, err := generateDaemonAPIKey()
	if err != nil {
		return err
	}
	keyFile, err := os.CreateTemp("", "reflect-web-*.key")
	if err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(keyFile.Name())
		mockup.DefaultManager().StopAll()
	}()
	_, writeErr := io.WriteString(keyFile, apiKey+"\n")
	closeErr := keyFile.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}

	secLog, err := securitylog.New(securitylog.DefaultDir())
	if err != nil {
		return fmt.Errorf("open web session audit log: %w", err)
	}
	factory := daemonSessionFactory(reflectconfig.LoadSettings(), logger.New(cmd.ErrOrStderr(), logger.Warn), secLog)
	srv := daemon.New(daemon.Config{
		Host: netutil.LoopbackHost, Port: port, APIKey: apiKey, BrowserPairingCode: pairCode,
		BrowserDocument:       browserDocumentProvider,
		BrowserTerminalAccess: browserTerminalAccess,
		BrowserPlugins:        browserInventory,
		BrowserSchedules:      browserScheduleControls,
		BrowserImages:         attachment.NewReusableFSStore(filepath.Join(storage.StateDir(), "attachments")),
		SecurityLog:           secLog,
		MaxAutonomy:           daemonAutonomyFromFlag(""),
		MaxAutonomySet:        true,
	}, factory)
	srv.SetReadyFn(daemonReadyProbe(factory))
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	addr, err := srv.Start()
	if err != nil {
		_ = secLog.Close()
		return err
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Stop(shutdown); runErr == nil {
			runErr = err
		}
	}()
	stopWatching, err := watchWebProfile(ctx, cmd)
	if err != nil {
		return err
	}
	defer stopWatching()
	url := "http://" + addr + "/"
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Reflect web: %s\nBrowser key file: %s\n", url, keyFile.Name()); err != nil {
		return err
	}
	if desktop != "" {
		return runDesktopWindow(ctx, desktop, url+"#pair="+pairCode)
	}
	if open, _ := cmd.Flags().GetBool("open"); open {
		if err := openBrowser(url + "#pair=" + pairCode); err != nil {
			if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "Open the address above and paste the key from the browser key file."); err != nil {
				return err
			}
		}
	}
	<-ctx.Done()
	return nil
}
