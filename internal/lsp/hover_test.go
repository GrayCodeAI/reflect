package lsp

import (
	"encoding/json"
	"testing"
)

// TestHoverContentsShapes covers every legal LSP hover contents shape:
// MarkupContent, MarkedString (object and plain string), and
// MarkedString[].
func TestHoverContentsShapes(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{"markup markdown verbatim", `{"kind":"markdown","value":"**alpha** docs"}`, "**alpha** docs", false},
		{"markup plaintext verbatim", `{"kind":"plaintext","value":"plain alpha"}`, "plain alpha", false},
		{"markedstring object fenced", `{"language":"go","value":"func alpha() int"}`, "```go\nfunc alpha() int\n```", false},
		{"markedstring object already fenced", "{\"language\":\"go\",\"value\":\"```go\\nfunc alpha() int\\n```\"}", "```go\nfunc alpha() int\n```", false},
		{"markedstring object empty value", `{"language":"go","value":""}`, "", false},
		{"plain string", `"plain alpha hover"`, "plain alpha hover", false},
		{"empty string", `""`, "", false},
		{"bare value object verbatim", `{"value":"bare value"}`, "bare value", false},
		{"array mixed joins with blank line", `["first part", {"language":"go","value":"func alpha() int"}, {"kind":"plaintext","value":"third part"}]`, "first part\n\n```go\nfunc alpha() int\n```\n\nthird part", false},
		{"array of strings", `["one","two"]`, "one\n\ntwo", false},
		{"array skips empty elements", `["one","",{"language":"go","value":""}]`, "one", false},
		{"empty array", `[]`, "", false},
		{"null contents", `null`, "", false},
		{"empty contents", ``, "", false},
		{"number is malformed", `42`, "", true},
		{"bool is malformed", `true`, "", true},
		{"array with malformed element", `["one",42]`, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseHoverContents(json.RawMessage(tc.raw))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseHoverContents(%s) = %q, want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseHoverContents(%s): %v", tc.raw, err)
			}
			if got != tc.want {
				t.Errorf("parseHoverContents(%s) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestHoverResultParsing(t *testing.T) {
	// Null / empty results mean "no hover at this position", not an error.
	for _, raw := range []string{"null", "", "  "} {
		hover, err := parseHoverResult(json.RawMessage(raw))
		if err != nil || hover != nil {
			t.Errorf("parseHoverResult(%q) = %v, %v; want nil, nil", raw, hover, err)
		}
	}

	hover, err := parseHoverResult(json.RawMessage(
		`{"contents":{"kind":"markdown","value":"**alpha** docs"},"range":{"start":{"line":2,"character":0},"end":{"line":2,"character":5}}}`,
	))
	if err != nil {
		t.Fatalf("parseHoverResult valid: %v", err)
	}
	if hover == nil || hover.Contents != "**alpha** docs" {
		t.Fatalf("hover = %+v, want markdown contents", hover)
	}
	if hover.Range == nil || hover.Range.Start.Line != 2 || hover.Range.End.Character != 5 {
		t.Fatalf("hover range = %+v, want 2:0-2:5 preserved", hover.Range)
	}

	// Missing contents decodes to an empty-text hover (callers render
	// that as "no hover"), not an error.
	hover, err = parseHoverResult(json.RawMessage(`{"range":{"start":{"line":0,"character":0},"end":{"line":0,"character":1}}}`))
	if err != nil || hover == nil || hover.Contents != "" {
		t.Fatalf("parseHoverResult no-contents = %+v, %v; want empty hover", hover, err)
	}

	if _, err := parseHoverResult(json.RawMessage(`{"contents":42}`)); err == nil {
		t.Fatal("malformed contents shape must error, not invent text")
	}
	if _, err := parseHoverResult(json.RawMessage(`{not json`)); err == nil {
		t.Fatal("malformed result JSON must error")
	}
}
