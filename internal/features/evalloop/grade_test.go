package evalloop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestGradeWASI(t *testing.T) {
	const correct = `package repair
type Item struct { Label string; Count int }
func solve(i Item) int { return len(i.Label) + i.Count }
`
	input := json.RawMessage(`[{"Label":"abc","Count":7},{"Count":-2}]`)
	want := json.RawMessage(`[1.0e1,-2.00]`)
	for _, tt := range []struct {
		name   string
		source string
		pass   bool
		detail string
	}{
		{"correct", correct, true, "2 checks passed"},
		{"wrong", strings.Replace(correct, "+ i.Count", "- i.Count", 1), false, "input 1: got -4, expected 1.0e1"},
		{"execution deadline", "package repair\nfunc solve(any) int { for {} }", false, "execution deadline"},
		{"initial memory limit", "package repair\nvar store [72<<20]byte\nfunc solve(s string) byte { return store[len(s)] }", false, "64 MiB memory"},
		{"wrong signature", "package repair\nfunc solve() {}", false, "did not compile"},
		{"exit without output", `package main
import "os"
func init() { os.Exit(0) }
func solve(any) int { return 0 }
`, false, "one JSON value per input"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pass, detail, err := Grade(t.Context(), []byte(tt.source), "solve", input, want)
			if err != nil || pass != tt.pass || !strings.Contains(detail, tt.detail) {
				t.Fatalf("Grade = %v, %q, %v", pass, detail, err)
			}
		})
	}
}

func TestGradeRejectedBeforeBuild(t *testing.T) {
	const directive = "package test\n//go:embed other.txt\nvar s string"
	const malformed = "package"
	for _, src := range []string{directive, malformed, strings.Repeat("a", maxGradeSource+1)} {
		pass, detail, err := Grade(t.Context(), []byte(src), "solve", json.RawMessage("[1]"), json.RawMessage("[2]"))
		if pass || err != nil || detail == "" {
			t.Fatalf("rejection = %v, %q, %v", pass, detail, err)
		}
	}
}

func TestGradeCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pass, _, err := Grade(ctx, nil, "solve", nil, nil)
	if pass || !errors.Is(err, context.Canceled) {
		t.Fatalf("Grade = %v, %v", pass, err)
	}
}

func TestGradeOutputBounds(t *testing.T) {
	w := &cappedOutput{limit: 8}
	if n, err := io.Copy(w, strings.NewReader("abcdefghijkl")); err != nil || n != 12 {
		t.Fatalf("io.Copy = %d, %v", n, err)
	}
	if n, err := io.WriteString(w, "more"); err != nil || n != 4 {
		t.Fatalf("io.WriteString = %d, %v", n, err)
	}
	if !w.overflow || w.buffer.String() != "abcdefgh" {
		t.Fatalf("overflow %v, output %q", w.overflow, w.buffer.String())
	}
}

func TestGradeValuePrecision(t *testing.T) {
	a, _ := gradeJSONArray([]byte(`[{"n":[9007199254740992]}]`))
	b, _ := gradeJSONArray([]byte(`[{"n":[9007199254740993]}]`))
	if equalGradeValue(a, b) {
		t.Fatal("graded adjacent large integers as equal")
	}
}
