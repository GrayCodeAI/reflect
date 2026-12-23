package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SpecInterviewTool records and reads structured discovery Q&A decisions in
// `.reflect/specs/<slug>/interview.md`. It pairs with AskUserQuestion so the
// model actively interviews the user and captures locked-in answers durably
// before drafting proposal/spec/design documents.
type SpecInterviewTool struct{}

// SpecInterviewEntry represents one recorded Q&A decision from a spec interview.
type SpecInterviewEntry struct {
	Question  string `json:"question"`
	Answer    string `json:"answer"`
	Decision  string `json:"decision,omitempty"`
	Rationale string `json:"rationale,omitempty"`
}

// SpecInterviewInput is the typed input for SpecInterviewTool.
type SpecInterviewInput struct {
	Action    string               `json:"action,omitempty"`
	Title     string               `json:"title,omitempty"`
	Question  string               `json:"question,omitempty"`
	Answer    string               `json:"answer,omitempty"`
	Decision  string               `json:"decision,omitempty"`
	Rationale string               `json:"rationale,omitempty"`
	Entries   []SpecInterviewEntry `json:"entries,omitempty"`
}

func (SpecInterviewTool) Name() string      { return "SpecInterview" }
func (SpecInterviewTool) Aliases() []string { return []string{"spec_interview", "interview"} }
func (SpecInterviewTool) Description() string {
	return "Record or read structured user-interview Q&A decisions in .reflect/specs/<slug>/interview.md. " +
		"Call after interviewing the user with AskUserQuestion so requirements, tradeoffs, and constraints are captured durably before writing spec/design docs."
}

// Schema returns the typed input schema.
func (SpecInterviewTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"action":    {Type: "string", Enum: []interface{}{"record", "read"}, Description: "record (default) to append Q&A decisions, or read to inspect recorded interview notes."},
			"title":     {Type: "string", Description: "Optional short title to initialize the spec directory if interviewing before Proposal."},
			"question":  {Type: "string", Description: "Question asked to the user (for recording a single entry)."},
			"answer":    {Type: "string", Description: "User's answer (for recording a single entry)."},
			"decision":  {Type: "string", Description: "Concrete product/technical decision derived from the answer."},
			"rationale": {Type: "string", Description: "Optional tradeoffs or reasoning behind the decision."},
			"entries": {
				Type:        "array",
				Description: "Optional batch of Q&A entries to record in one call.",
				Items: &SchemaProperty{
					Type: "object",
					Properties: map[string]SchemaProperty{
						"question":  {Type: "string"},
						"answer":    {Type: "string"},
						"decision":  {Type: "string"},
						"rationale": {Type: "string"},
					},
					Required: []string{"question", "answer"},
				},
			},
		},
	}
}

func (SpecInterviewTool) Parameters() map[string]interface{} {
	return specInterviewSchema.ToJSONSchema()
}

var specInterviewSchema = SpecInterviewTool{}.Schema()

func (SpecInterviewTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[SpecInterviewInput]("SpecInterview", input)
	if err != nil {
		return "", err
	}
	action := strings.ToLower(strings.TrimSpace(p.Action))
	if action == "" {
		action = "record"
	}

	switch action {
	case "read":
		dir, err := specDir(ctx)
		if err != nil {
			return "", err
		}
		data, err := os.ReadFile(filepath.Join(dir, "interview.md")) // #nosec G304 -- spec dir validated by specDir/reSpecSlug
		if err != nil {
			if os.IsNotExist(err) {
				return "No interview notes recorded yet for this spec.", nil
			}
			return "", fmt.Errorf("read interview.md: %w", err)
		}
		return string(data), nil

	case "record":
		const maxSpecInterviewBatch = 256
		if len(p.Entries) > maxSpecInterviewBatch {
			return "", fmt.Errorf("spec_interview: too many entries (%d > %d)", len(p.Entries), maxSpecInterviewBatch)
		}
		var entries []SpecInterviewEntry
		if strings.TrimSpace(p.Question) != "" || strings.TrimSpace(p.Answer) != "" {
			entries = append(entries, SpecInterviewEntry{
				Question:  p.Question,
				Answer:    p.Answer,
				Decision:  p.Decision,
				Rationale: p.Rationale,
			})
		}
		entries = append(entries, p.Entries...)
		if len(entries) == 0 {
			return "", fmt.Errorf("question and answer (or entries) are required")
		}
		for i, e := range entries {
			if strings.TrimSpace(e.Question) == "" || strings.TrimSpace(e.Answer) == "" {
				return "", fmt.Errorf("entry %d: both question and answer are required", i+1)
			}
		}

		slug, err := specSlug(ctx)
		if err != nil {
			return "", err
		}
		if slug == "" {
			seed := strings.TrimSpace(p.Title)
			if seed == "" {
				seed = firstLine(entries[0].Question)
			}
			slug = fmt.Sprintf("%s-%d", slugify(seed), time.Now().Unix())
			if err := setSpecSlug(ctx, slug); err != nil {
				return "", err
			}
		}
		if !reSpecSlug.MatchString(slug) {
			return "", fmt.Errorf("invalid active spec slug")
		}
		cwd, err := workspaceDir(ctx)
		if err != nil {
			return "", err
		}
		dir := filepath.Join(cwd, ".reflect", "specs", slug)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", fmt.Errorf("mkdir: %w", err)
		}
		path := filepath.Join(dir, "interview.md")

		existing, err := os.ReadFile(path) // #nosec G304 -- validated slug under .reflect/specs
		if err != nil && !os.IsNotExist(err) {
			return "", fmt.Errorf("read interview.md: %w", err)
		}

		var b strings.Builder
		if len(existing) == 0 {
			b.WriteString("# Spec Interview Decisions\n\n")
		} else {
			b.Write(existing)
			if !strings.HasSuffix(string(existing), "\n") {
				b.WriteByte('\n')
			}
			b.WriteByte('\n')
		}

		ts := time.Now().UTC().Format(time.RFC3339)
		for _, e := range entries {
			fmt.Fprintf(&b, "## Q: %s\n", strings.TrimSpace(e.Question))
			fmt.Fprintf(&b, "- **Recorded:** %s\n", ts)
			fmt.Fprintf(&b, "- **Answer:** %s\n", strings.TrimSpace(e.Answer))
			if d := strings.TrimSpace(e.Decision); d != "" {
				fmt.Fprintf(&b, "- **Decision:** %s\n", d)
			}
			if r := strings.TrimSpace(e.Rationale); r != "" {
				fmt.Fprintf(&b, "- **Rationale:** %s\n", r)
			}
			b.WriteByte('\n')
		}

		if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
			return "", fmt.Errorf("write interview.md: %w", err)
		}
		if tc := GetToolContext(ctx); tc != nil && tc.ClarificationRecord != nil {
			for _, e := range entries {
				tc.ClarificationRecord(e.Question, e.Answer, e.Decision)
			}
		}
		return fmt.Sprintf("Recorded %d interview decision(s) in %s (spec slug: %s).", len(entries), path, slug), nil

	default:
		return "", fmt.Errorf("unknown action %q (want 'record' or 'read')", p.Action)
	}
}
