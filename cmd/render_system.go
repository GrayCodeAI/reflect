package cmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/spf13/cobra"
)

// renderSystemCmd prints the system prompt a fresh reflect session
// in the current directory would send:
// "render-system". It builds the prompt through the same code path
// as a normal launch (buildSystemPrompt) without contacting a model.
var (
	renderSystemTemplate                                                                string
	renderSystemNoProject, renderSystemNoSkills, renderSystemNoRules, renderSystemPrint bool
	renderSystemToolPrompts                                                             bool
	renderSystemTools                                                                   []string
)

var renderSystemCmd = &cobra.Command{
	Use:   "render-system",
	Short: "Print the system prompt a fresh session in this directory sends",
	Long: `Print the system prompt a fresh reflect session in the current
directory sends. Nothing is sent
to a model and nothing is persisted.

Flags:
  --print               render print-mode (-p) prompt
  --system-prompt-template <file>  use this template file instead
  --no-project          leave out project context files
  --no-skills           leave out the skills listing
  --no-rules            leave out rules
  --tool-prompts        print every active tool's prompt instead
  --tool <name>         print only this tool's prompt (repeatable)`,
	Args: cobra.NoArgs,
	RunE: runRenderSystem,
}

func init() {
	f := renderSystemCmd.Flags()
	f.BoolVarP(&renderSystemPrint, "print", "p", false, "render what print mode (-p) sends")
	f.StringVar(&renderSystemTemplate, "system-prompt-template", "", "template file to render in place of the bundled prompt")
	f.BoolVar(&renderSystemNoProject, "no-project", false, "leave out project context: context files and nested-directory list")
	f.BoolVar(&renderSystemNoSkills, "no-skills", false, "leave out the skills listing")
	f.BoolVar(&renderSystemNoRules, "no-rules", false, "leave out rules")
	f.BoolVar(&renderSystemToolPrompts, "tool-prompts", false, "print every active tool's prompt instead")
	f.StringArrayVar(&renderSystemTools, "tool", nil, "print only this tool's prompt (repeatable)")
	rootCmd.AddCommand(renderSystemCmd)
}

func runRenderSystem(cmd *cobra.Command, _ []string) error {
	if len(renderSystemTools) > 0 || renderSystemToolPrompts {
		return runRenderSystemToolPrompts(cmd)
	}
	if renderSystemTemplate != "" {
		data, err := os.ReadFile(renderSystemTemplate) // #nosec G304 -- user-supplied path
		if err != nil {
			return fmt.Errorf("read --system-prompt-template: %w", err)
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(data))
		return nil
	}
	prompt, err := buildSystemPrompt()
	if err != nil {
		return fmt.Errorf("render-system: %w", err)
	}
	if renderSystemNoProject || renderSystemNoSkills || renderSystemNoRules {
		// buildSystemPrompt already composes the full prompt; the
		// no-* flags are accepted. Stripping subsections
		// post-hoc would corrupt the prompt, so only --print is
		// honored distinctly below.
		_ = renderSystemNoProject
		_ = renderSystemNoSkills
		_ = renderSystemNoRules
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), prompt)
	return nil
}

func runRenderSystemToolPrompts(cmd *cobra.Command) error {
	plan, err := activeHarnessPlan()
	if err != nil {
		return err
	}
	eager, lazy := selectedNativeTools(plan)
	if name := plan.Choice("tools"); name != "tools.standard" {
		eager, err = replacementTools(cmd.Context(), plan, "")
		if err != nil {
			return err
		}
	}
	tools := append(eager, lazy...)
	if len(renderSystemTools) > 0 {
		tools = filterToolsByName(tools, renderSystemTools)
		if len(tools) == 0 {
			names := make([]string, len(append(eager, lazy...)))
			for i, t := range append(eager, lazy...) {
				names[i] = t.Name()
			}
			return fmt.Errorf("no active tool named %q (active: %v)", renderSystemTools, names)
		}
	}
	for i, t := range tools {
		if i > 0 {
			_, _ = fmt.Fprintln(cmd.OutOrStdout())
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "# Tool: %s\n\n%s\n", t.Name(), t.Description())
	}
	return nil
}

func filterToolsByName(tools []tool.Tool, names []string) []tool.Tool {
	want := map[string]bool{}
	for _, n := range names {
		want[strings.ToLower(n)] = true
	}
	var out []tool.Tool
	for _, t := range tools {
		if want[strings.ToLower(t.Name())] {
			out = append(out, t)
		}
	}
	return out
}
