package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// P0-3 honesty: in a release-config binary (no media engine, no computer
// backend, CGO_ENABLED=0) the three seam-only tools must say so in their
// errors, descriptions, and status helpers — never present as working.

func TestMediaBackendNotConfigured(t *testing.T) {
	SetMediaEngine(nil)
	if MediaBackendAvailable() {
		t.Fatal("MediaBackendAvailable = true with no engine installed")
	}
	status := MediaBackendStatus()
	if status.Wired || !strings.Contains(status.Detail, "unwired") || !strings.Contains(status.Detail, "REFLECT_MEDIA") || !strings.Contains(status.Detail, "REFLECT_MEDIA_API_KEY") || strings.Contains(status.Detail, "media_engine") {
		t.Fatalf("MediaBackendStatus = %+v, want unwired naming REFLECT_MEDIA + credential env vars, with no build-tag prerequisite", status)
	}
	if desc := (GenerateMediaTool{}).Description(); !strings.Contains(desc, "Unavailable") || !strings.Contains(desc, "REFLECT_MEDIA") {
		t.Fatalf("GenerateMedia description must disclose the unwired backend: %q", desc)
	}
	_, err := (GenerateMediaTool{}).Execute(context.Background(), json.RawMessage(`{"kind":"image","prompt":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "backend not configured") || !strings.Contains(err.Error(), "no media engine installed") || !strings.Contains(err.Error(), "REFLECT_MEDIA") {
		t.Fatalf("GenerateMedia error = %v, want backend-not-configured naming the prerequisite", err)
	}
}

func TestComputerBackendNotConfigured(t *testing.T) {
	SetComputerBackend(nil)
	if ComputerBackendAvailable() {
		t.Fatal("ComputerBackendAvailable = true with no backend installed")
	}
	status := ComputerBackendStatus()
	if status.Wired || !strings.Contains(status.Detail, "unwired") || !strings.Contains(status.Detail, "SetComputerBackend") {
		t.Fatalf("ComputerBackendStatus = %+v, want unwired naming SetComputerBackend", status)
	}
	if desc := (ComputerUseTool{}).Description(); !strings.Contains(desc, "Unavailable") || !strings.Contains(desc, "SetComputerBackend") {
		t.Fatalf("ComputerUse description must disclose the unwired backend: %q", desc)
	}
	_, err := (ComputerUseTool{}).Execute(context.Background(), json.RawMessage(`{"action":"snapshot"}`))
	if err == nil || !strings.Contains(err.Error(), "backend not configured") || !strings.Contains(err.Error(), "no computer backend") || !strings.Contains(err.Error(), "no production backend is wired") {
		t.Fatalf("ComputerUse error = %v, want backend-not-configured naming the prerequisite", err)
	}
}

func TestCodeMatchBackendNotConfiguredWithoutCGO(t *testing.T) {
	status := CodeMatchBackendStatus()
	if CodeMatchAvailable() {
		// cgo test binary: the tool is genuinely available; only assert the
		// status agrees with the availability helper.
		if !status.Wired {
			t.Fatalf("CodeMatchBackendStatus = %+v, want wired when CodeMatchAvailable", status)
		}
		return
	}
	if status.Wired || !strings.Contains(status.Detail, "unwired") || !strings.Contains(status.Detail, "cgo") {
		t.Fatalf("CodeMatchBackendStatus = %+v, want unwired naming cgo", status)
	}
	if desc := (CodeMatchTool{}).Description(); !strings.Contains(desc, "Unavailable") || !strings.Contains(desc, "cgo") {
		t.Fatalf("CodeMatch description must disclose the cgo requirement: %q", desc)
	}
	_, err := (CodeMatchTool{}).Execute(testCtx(), json.RawMessage(`{"pattern":"(x)","path":"`+t.TempDir()+`","language":"go"}`))
	if err == nil || !strings.Contains(err.Error(), "backend not configured") || !strings.Contains(err.Error(), "CodeMatch requires a cgo build") {
		t.Fatalf("CodeMatch error = %v, want backend-not-configured naming cgo", err)
	}
}

func TestMediaAndComputerBackendWiredStatus(t *testing.T) {
	SetMediaEngine(mockMediaEngine{})
	SetComputerBackend(mockComputer{})
	t.Cleanup(func() {
		SetMediaEngine(nil)
		SetComputerBackend(nil)
	})
	if !MediaBackendAvailable() || !ComputerBackendAvailable() {
		t.Fatal("availability helpers must report wired once backends are installed")
	}
	if status := MediaBackendStatus(); !status.Wired || !strings.Contains(status.Detail, "mock") || !strings.Contains(status.Detail, "video generation is not wired") {
		t.Fatalf("MediaBackendStatus = %+v, want wired (mock) with video caveat", status)
	}
	if status := ComputerBackendStatus(); !status.Wired || !strings.Contains(status.Detail, "mock") {
		t.Fatalf("ComputerBackendStatus = %+v, want wired (mock)", status)
	}
	if desc := (GenerateMediaTool{}).Description(); strings.Contains(desc, "Unavailable in this build") {
		t.Fatalf("wired GenerateMedia description must not claim unavailable: %q", desc)
	}
	if desc := (ComputerUseTool{}).Description(); strings.Contains(desc, "Unavailable in this build") {
		t.Fatalf("wired ComputerUse description must not claim unavailable: %q", desc)
	}
}
