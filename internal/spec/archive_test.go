package spec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArchiveAndRestart_ArchivesPreservesMockupsAndChainsLearnings(t *testing.T) {
	dir := t.TempDir()
	slug := "billing-123"
	specDir := filepath.Join(dir, ".reflect", "specs", slug)
	mockupsDir := filepath.Join(specDir, "mockups")
	if err := os.MkdirAll(mockupsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(specDir, "spec.md"), []byte("# Old Spec"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mockupsDir, "index.html"), []byte("<h1>Approved Flow</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := ArchiveAndRestart(dir, slug, RestartOptions{
		Reason:      "Event sourcing overcomplicated billing state",
		WhatWorked:  "Interactive checkout HTML mockup",
		Constraints: "Use simple relational ledger rows",
		KeepMockups: true,
	})
	if err != nil {
		t.Fatalf("ArchiveAndRestart failed: %v", err)
	}
	if res.NewSlug != "billing-123-v2" {
		t.Fatalf("NewSlug=%q, want billing-123-v2", res.NewSlug)
	}
	if !res.MockupsCarried {
		t.Fatal("expected MockupsCarried=true")
	}
	if _, err := os.Stat(specDir); !os.IsNotExist(err) {
		t.Fatal("expected old spec dir moved to archive")
	}
	if _, err := os.Stat(filepath.Join(res.ArchiveDir, "spec.md")); err != nil {
		t.Fatalf("expected archived spec.md: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.NewSpecDir, "mockups", "index.html")); err != nil {
		t.Fatalf("expected carried mockup index.html: %v", err)
	}
	learningsBytes, err := os.ReadFile(res.LearningsPath)
	if err != nil {
		t.Fatal(err)
	}
	learnings := string(learningsBytes)
	for _, want := range []string{"Event sourcing overcomplicated", "Interactive checkout HTML mockup", "Use simple relational ledger rows"} {
		if !strings.Contains(learnings, want) {
			t.Errorf("learnings.md missing %q:\n%s", want, learnings)
		}
	}

	// Second restart increments version and chains prior learnings.
	res2, err := ArchiveAndRestart(dir, res.NewSlug, RestartOptions{
		Reason:      "Webhook idempotency needs a unique key",
		KeepMockups: false,
	})
	if err != nil {
		t.Fatalf("second ArchiveAndRestart failed: %v", err)
	}
	if res2.NewSlug != "billing-123-v3" || res2.AttemptNumber != 2 {
		t.Fatalf("unexpected second restart result: %+v", res2)
	}
	if res2.MockupsCarried {
		t.Fatal("expected MockupsCarried=false when KeepMockups=false")
	}
	learnings2, _ := os.ReadFile(res2.LearningsPath)
	if !strings.Contains(string(learnings2), "Event sourcing overcomplicated") || !strings.Contains(string(learnings2), "Webhook idempotency") {
		t.Fatalf("expected chained learnings, got:\n%s", string(learnings2))
	}
}
