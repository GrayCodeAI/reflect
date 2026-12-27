package cmd

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/observability/logger"
	"github.com/GrayCodeAI/reflect/internal/spec"
	"github.com/spf13/cobra"
)

type specRunOptions struct {
	slug      string
	verifyCmd string
	repoDir   string
	model     string
	autoLevel string
	sandbox   string
	maxTasks  int
	retries   int
	bestOf    int
	parallel  bool
}

var specCmd = &cobra.Command{
	Use:   "spec",
	Short: "Manage spec-driven development workflows and fresh-context task loops",
}

func newSpecRunCmd() *cobra.Command {
	var o specRunOptions
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run tasks from tasks.md sequentially in fresh isolated session contexts",
		Example: "  reflect spec run --verify \"go test ./...\"\n" +
			"  reflect spec run --slug auth-redesign --max 3",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.run(cmd)
		},
	}
	cmd.Flags().StringVar(&o.slug, "slug", "", "Spec slug under .reflect/specs (defaults to newest spec with unchecked tasks)")
	cmd.Flags().StringVar(&o.verifyCmd, "verify", "", "Shell verification command run after every task slice (defaults to testrunner auto-detect)")
	cmd.Flags().StringVar(&o.repoDir, "repo", ".", "Repository directory containing .reflect/specs")
	cmd.Flags().StringVar(&o.model, "model", "", "Model override for slice execution")
	cmd.Flags().StringVar(&o.autoLevel, "auto", "", "Autonomy level for slice sessions: supervised|basic|semi|full|yolo")
	cmd.Flags().StringVar(&o.sandbox, "sandbox", "", "Sandbox mode for slice Bash commands: auto|os|docker|off")
	cmd.Flags().IntVar(&o.maxTasks, "max", 0, "Maximum number of tasks to complete in this run (0 = all remaining)")
	cmd.Flags().IntVar(&o.retries, "retries", 0, "Retries per task when verification fails (0 = default 2 retries; < 0 disables retries)")
	cmd.Flags().IntVar(&o.bestOf, "best-of", 0, "Compete N candidate worktrees per slice and keep the smallest passing diff (<=5)")
	cmd.Flags().BoolVar(&o.parallel, "parallel", false, "Run independent/disjoint task groups concurrently in isolated git worktrees")
	return cmd
}

func init() {
	specCmd.AddCommand(newSpecRunCmd())
}

func (o *specRunOptions) run(cmd *cobra.Command) error {
	repoDir, err := filepath.Abs(strings.TrimSpace(o.repoDir))
	if err != nil {
		return fmt.Errorf("resolve repo path: %w", err)
	}
	slug := strings.TrimSpace(o.slug)
	if slug == "" {
		slug, err = spec.LatestSpecWithTasks(repoDir)
		if err != nil {
			return err
		}
		if slug == "" {
			return fmt.Errorf("no spec with tasks.md found under %s", filepath.Join(repoDir, ".reflect", "specs"))
		}
	}

	settings := reflectconfig.LoadSettings()
	systemPrompt, err := buildSystemPromptWithOptions(repoDir, true, true)
	if err != nil {
		return fmt.Errorf("build system prompt: %w", err)
	}
	factory := newConfiguredReflectSessionFactory(settings, logger.New(io.Discard, logger.Error))

	cfg := engine.SpecLoopConfig{
		Slug:              slug,
		RepoDir:           repoDir,
		MaxTasks:          o.maxTasks,
		MaxRetriesPerTask: o.retries,
		VerifyCmd:         o.verifyCmd,
		BestOf:            o.bestOf,
		Parallel:          o.parallel,
		Sandbox:           o.sandbox,
		SessionFactory: func(_ spec.Task, _ int) (*engine.Session, error) {
			sess, err := factory(repoDir, systemPrompt, o.model)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(o.autoLevel) != "" {
				sess.PermSvc().SetAutonomy(safety.ParseAutonomyLevel(o.autoLevel))
			}
			return sess, nil
		},
		OnProgress: func(ev engine.SpecLoopProgress) {
			switch ev.Phase {
			case "start":
				cmd.Printf("[slice %d/%d] %s\n", ev.Attempt, ev.MaxAttempts, ev.Detail)
			case "verify_pass":
				cmd.Printf("  [verify OK] %s\n", ev.Detail)
			case "verify_fail":
				cmd.Printf("  [verify FAIL] %s\n", ev.Detail)
			case "task_done":
				cmd.Printf("  [done] Checked off in tasks.md\n")
			}
		},
	}

	ctx, stop := interruptible(cmd.Context())
	defer stop()
	res, runErr := engine.RunSpecLoop(ctx, nil, cfg)
	cmd.Println(formatSpecLoopSummary(res, runErr))
	if interrupted := interruptedBy(ctx); interrupted != nil {
		return interrupted
	}
	if runErr != nil {
		return runErr
	}
	if res.StoppedReason == "verify_failed" || res.StoppedReason == "agent_error" {
		return fmt.Errorf("spec loop stopped: %s", res.StoppedReason)
	}
	return nil
}
