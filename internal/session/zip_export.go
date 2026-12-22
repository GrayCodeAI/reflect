package session

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// ExportZIPOptions configures portable session ZIP archive export.
// Ported from DeepSeek-Harness session-query/session-log-export.
type ExportZIPOptions struct {
	RedactSecrets       bool
	IncludeSubagents    bool
	IncludeSystemPrompt bool
	// SessionsDir optionally overrides the session store root when loading subagents.
	SessionsDir string
}

// ExportSessionZIP writes a self-contained ZIP archive holding session.jsonl,
// session.md, any subagents/<id>/session.jsonl descendants, and deduplicated
// media/<sha256>.<ext> attachments referenced in messages.
func ExportSessionZIP(sess *Session, opts ExportZIPOptions) ([]byte, error) {
	if sess == nil {
		return nil, fmt.Errorf("session is required")
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	if err := writeZIPSessionEntries(zw, "", sess, opts); err != nil {
		return nil, err
	}

	seenMedia := make(map[string]bool)
	if err := writeSessionMediaToZIP(zw, sess, seenMedia); err != nil {
		return nil, err
	}

	if opts.IncludeSubagents {
		entries, err := listChildSessions(sess.ID, opts.SessionsDir)
		if err == nil {
			for _, child := range entries {
				prefix := "subagents/" + child.ID + "/"
				if err := writeZIPSessionEntries(zw, prefix, child, opts); err != nil {
					return nil, err
				}
				if err := writeSessionMediaToZIP(zw, child, seenMedia); err != nil {
					return nil, err
				}
			}
		}
	}

	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("close zip archive: %w", err)
	}
	return buf.Bytes(), nil
}

func writeZIPSessionEntries(zw *zip.Writer, prefix string, sess *Session, opts ExportZIPOptions) error {
	jsonl, err := serializeSessionJSONL(sess, opts.RedactSecrets)
	if err != nil {
		return err
	}
	if err := writeZIPFile(zw, prefix+"session.jsonl", jsonl); err != nil {
		return err
	}

	exporter := NewSessionExporter()
	exporter.RedactSecrets = opts.RedactSecrets
	exporter.IncludeSystemPrompt = opts.IncludeSystemPrompt
	exported := ConvertSessionForExport(sess)
	md, err := exporter.Export(exported, FormatMarkdown)
	if err != nil {
		return err
	}
	return writeZIPFile(zw, prefix+"session.md", []byte(md))
}

// ConvertSessionForExport maps a persisted Session into ExportedSession cleanly.
func ConvertSessionForExport(sess *Session) *ExportedSession {
	exp := &ExportedSession{
		ID:        sess.ID,
		Model:     sess.Model,
		Provider:  sess.Provider,
		CreatedAt: sess.CreatedAt,
		Messages:  make([]ExportedMessage, 0, len(sess.Messages)),
		Metadata: map[string]string{
			"cwd":   sess.CWD,
			"name":  sess.Name,
			"space": sess.Space,
		},
	}
	for _, m := range sess.Messages {
		em := ExportedMessage{
			Role:    m.Role,
			Content: m.Content,
		}
		if len(m.ToolUse) > 0 {
			em.ToolName = m.ToolUse[0].Name
			exp.Stats.ToolCalls += len(m.ToolUse)
		}
		if len(m.ToolResults) > 0 {
			em.ToolResult = m.ToolResults[0].Content
		}
		switch m.Role {
		case "user":
			exp.Stats.UserMessages++
		case "assistant":
			exp.Stats.AssistantMessages++
		}
		exp.Messages = append(exp.Messages, em)
	}
	exp.Stats.TotalMessages = len(exp.Messages)
	exp.Stats.TotalTokens = sess.PromptTokens + sess.CompletionTokens
	return exp
}

func serializeSessionJSONL(sess *Session, redact bool) ([]byte, error) {
	var out bytes.Buffer
	cp := *sess
	events := sess.Events
	cp.Messages = nil
	cp.Events = nil
	if redact {
		cp.Name, cp.BranchSummary = redactSecretString(cp.Name), redactSecretString(cp.BranchSummary)
		events = redactEvents(events)
	}
	hdr, err := json.Marshal(cp)
	if err != nil {
		return nil, err
	}
	out.Write(hdr)
	out.WriteByte('\n')

	for _, m := range sess.Messages {
		mc := m
		if redact {
			mc.Content = redactSecretString(mc.Content)
			mc.Thinking = redactSecretString(mc.Thinking)
			mc.ContentParts = slices.Clone(mc.ContentParts)
			for i := range mc.ContentParts {
				mc.ContentParts[i].Text = redactSecretString(mc.ContentParts[i].Text)
			}
			mc.ToolUse = slices.Clone(mc.ToolUse)
			for i := range mc.ToolUse {
				mc.ToolUse[i].Arguments = redactToolArguments(mc.ToolUse[i].Arguments)
			}
			if len(mc.ToolResults) > 0 {
				trs := make([]ToolResult, len(mc.ToolResults))
				for i, tr := range mc.ToolResults {
					trs[i] = tr
					trs[i].Content = redactSecretString(tr.Content)
				}
				mc.ToolResults = trs
			}
		}
		line, err := json.Marshal(mc)
		if err != nil {
			return nil, err
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	for _, ev := range events {
		line, err := json.Marshal(ev)
		if err != nil {
			return nil, err
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	return out.Bytes(), nil
}

func writeSessionMediaToZIP(zw *zip.Writer, sess *Session, seen map[string]bool) error {
	for _, m := range sess.Messages {
		for _, rawImg := range m.Images {
			ext, data := parseDataImage(rawImg)
			if len(data) == 0 {
				continue
			}
			sum := sha256.Sum256(data)
			name := "media/" + hex.EncodeToString(sum[:16]) + "." + ext
			if seen[name] {
				continue
			}
			seen[name] = true
			if err := writeZIPFile(zw, name, data); err != nil {
				return err
			}
		}
	}
	return nil
}

func parseDataImage(s string) (ext string, raw []byte) {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "data:image/") {
		return "", nil
	}
	rest := strings.TrimPrefix(trimmed, "data:image/")
	semi := strings.Index(rest, ";base64,")
	if semi <= 0 {
		return "", nil
	}
	sub := rest[:semi]
	switch sub {
	case "png", "jpeg", "webp", "gif":
	case "jpg":
		sub = "jpeg"
	default:
		return "", nil
	}
	decoded, err := base64.StdEncoding.DecodeString(rest[semi+len(";base64,"):])
	if err != nil {
		return "", nil
	}
	return sub, decoded
}

func listChildSessions(parentID, dir string) ([]*Session, error) {
	entries, err := List()
	if err != nil {
		return nil, err
	}
	var children []*Session
	for _, e := range entries {
		if e.ParentSessionID != parentID {
			continue
		}
		var loaded *Session
		if dir != "" {
			loaded, err = LoadFromDir(dir, e.ID)
		} else {
			loaded, err = Load(e.ID)
		}
		if err == nil && loaded != nil {
			children = append(children, loaded)
		}
	}
	return children, nil
}

func writeZIPFile(zw *zip.Writer, path string, data []byte) error {
	w, err := zw.Create(path)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func redactSecretString(s string) string {
	if s == "" {
		return s
	}
	return RedactSecrets(s)
}
