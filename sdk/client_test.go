package sdk_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/cmd"
	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/sdk"
)

// The test executable also serves as the real Reflect CLI subprocess for this
// test, so go test works without a preinstalled binary or model credentials.
func init() {
	if os.Getenv("REFLECT_SDK_TEST_CHILD") == "1" {
		if err := cmd.Execute(); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func TestQueuedPromptsCloseAndColdResume(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	root := t.TempDir()
	second := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	opts := sdk.Options{
		Executable: exe, Profile: "offline", Env: []string{
			"REFLECT_SDK_TEST_CHILD=1", "REFLECT_CONFIG_DIR=" + filepath.Join(root, "config"),
			"REFLECT_STATE_DIR=" + filepath.Join(root, "state"), "REFLECT_SESSION_BACKEND=jsonl",
		},
	}
	start := func() *sdk.Client {
		t.Helper()
		client, err := sdk.Launch(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		return client
	}
	c := start()
	id, err := c.NewSession(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{"first", "second"} {
		if _, err := c.Enqueue(ctx, id, prompt); err != nil {
			t.Fatal(err)
		}
	}
	last, err := c.Enqueue(ctx, id, "third")
	if err != nil {
		t.Fatal(err)
	}
	result, err := last.Wait(ctx)
	if err != nil || result.Output == "" || result.StopReason != "end_turn" {
		t.Fatalf("completion = %+v, %v", result, err)
	}
	other := start()
	if _, err := other.LoadSession(ctx, id); err == nil {
		t.Fatal("a second process acquired a live session")
	}
	if err := c.SetMode(ctx, id, "review"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetWorkspace(ctx, id, second); err != nil {
		t.Fatal(err)
	}
	statusBefore, err := c.Status(ctx, id)
	if err != nil || statusBefore.WorkMode != "review" {
		t.Fatalf("mode lost while moving workspace: %+v, %v", statusBefore, err)
	}
	var replayed []uint64
	for ev, err := range c.FollowEvents(ctx, id, 0, 8) {
		if err != nil {
			t.Fatal(err)
		}
		replayed = append(replayed, ev.Seq)
		if len(replayed) == 3 {
			break // checkpoint partway through a page
		}
	}
	if err := c.ReleaseSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Status(ctx, id); err == nil {
		t.Fatal("released session is still active")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	summary, err := other.LoadSession(ctx, id)
	if err != nil || summary.MessageCount != 6 {
		t.Fatalf("cold resume = %+v, %v", summary, err)
	}
	status, err := other.Status(ctx, id)
	if err != nil || status.CWD != second || status.WorkMode != "review" || status.Provider != "offline" || status.Model != "diagnostic" {
		t.Fatalf("restored state = %+v, %v", status, err)
	}
	if _, err := other.Prompt(ctx, id, "fourth"); err != nil {
		t.Fatal(err)
	}
	var wire []sdk.Event
	var user []string
	var after uint64
	for {
		page, err := other.Events(ctx, id, after, 5)
		if err != nil {
			t.Fatal(err)
		}
		wire = append(wire, page.Events...)
		for _, ev := range page.Events {
			if ev.Type == eventlog.UserMessage {
				var m struct{ Content string }
				if err := json.Unmarshal(ev.Data, &m); err != nil {
					t.Fatal(err)
				}
				user = append(user, m.Content)
			}
		}
		if !page.More {
			break
		}
		if page.Next <= after {
			t.Fatal("journal cursor stalled")
		}
		after = page.Next
	}
	if !slices.Equal(user, []string{"first", "second", "third", "fourth"}) {
		t.Fatalf("durable prompt order %v", user)
	}
	for ev, err := range other.FollowEvents(ctx, id, replayed[len(replayed)-1], 2) {
		if err != nil {
			t.Fatal(err)
		}
		replayed = append(replayed, ev.Seq)
		if ev.Seq >= wire[len(wire)-1].Seq {
			break
		}
	}
	var want []uint64
	for _, ev := range wire {
		want = append(want, ev.Seq)
	}
	if !slices.Equal(replayed, want) {
		t.Fatalf("partial-page replay after restart: %v, want %v", replayed, want)
	}
	events, err := eventlog.DecodeWire(wire)
	if err != nil {
		t.Fatal(err)
	}
	if err := eventlog.ValidateRelations(events); err != nil {
		t.Fatalf("resumed journal: %v", err)
	}
}
