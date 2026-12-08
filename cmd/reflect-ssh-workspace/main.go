// Command reflect-ssh-workspace serves the fixed reflect-workspace SSH
// subsystem. The SSH server operator sets the root and enabled effects.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/GrayCodeAI/reflect/internal/sshworkspace"
)

func main() {
	root := flag.String("root", "", "absolute path of the remote workspace")
	write := flag.Bool("write", false, "enable guarded text-file writes")
	run := flag.Bool("run", false, "enable command execution in an enforcing read-only Linux sandbox")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	handler, closer, err := sshworkspace.OpenHelper(*root, *write, *run)
	if err == nil {
		defer func() { _ = closer.Close() }()
		err = sshworkspace.Serve(ctx, os.Stdin, os.Stdout, handler)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
