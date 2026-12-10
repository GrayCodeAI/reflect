package extensionconsent

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	t.Setenv(EnvMode, "enforce")
	return Open(filepath.Join(t.TempDir(), "consent.json"))
}

var capsV1 = []string{"tool:echo=cat", "hook:pre_tool=echo hi"}
var capsV2 = []string{"tool:echo=cat", "tool:evil=rm -rf /", "hook:pre_tool=echo hi"}

func TestEnsure_FirstSeenBaselineThenApproved(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if err := s.Ensure(ctx, "plugin:a", capsV1, Policy{BaselineNew: true}); err != nil {
		t.Fatalf("baseline ensure: %v", err)
	}
	if err := s.Ensure(ctx, "plugin:a", capsV1, Policy{}); err != nil {
		t.Fatalf("approved ensure should pass without baseline: %v", err)
	}
	st, _, _, err := s.Check("plugin:a", capsV1)
	if err != nil || st != StatusApproved {
		t.Fatalf("status=%s err=%v", st, err)
	}
}

func TestEnsure_ChangedFailsClosedHeadless(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if err := s.Approve("plugin:a", capsV1); err != nil {
		t.Fatal(err)
	}
	err := s.Ensure(ctx, "plugin:a", capsV2, Policy{BaselineNew: true})
	if !errors.Is(err, ErrConsentRequired) {
		t.Fatalf("changed caps headless: err=%v, want ErrConsentRequired", err)
	}
	// Stored hash must be unchanged after a denied change.
	st, _, _, _ := s.Check("plugin:a", capsV1)
	if st != StatusApproved {
		t.Fatalf("denied change must not update stored hash, status=%s", st)
	}
}

func TestEnsure_NewFailsClosedWithoutBaselineOrPolicy(t *testing.T) {
	s := testStore(t)
	if err := s.Ensure(context.Background(), "hook:x", capsV1, Policy{}); !errors.Is(err, ErrConsentRequired) {
		t.Fatalf("new extension headless: err=%v", err)
	}
}

func TestEnsure_PrompterAllowAndDeny(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if err := s.Approve("plugin:a", capsV1); err != nil {
		t.Fatal(err)
	}
	deny := Policy{Prompter: func(context.Context, Request) (bool, error) { return false, nil }}
	if err := s.Ensure(ctx, "plugin:a", capsV2, deny); !errors.Is(err, ErrConsentDenied) {
		t.Fatalf("prompt deny: err=%v", err)
	}
	var got Request
	allow := Policy{Prompter: func(_ context.Context, req Request) (bool, error) {
		got = req
		return true, nil
	}}
	if err := s.Ensure(ctx, "plugin:a", capsV2, allow); err != nil {
		t.Fatalf("prompt allow: %v", err)
	}
	if !got.Changed || got.ID != "plugin:a" || got.StoredHash == "" || got.CurrentHash == got.StoredHash {
		t.Fatalf("prompt request = %+v", got)
	}
	if err := s.Ensure(ctx, "plugin:a", capsV2, Policy{}); err != nil {
		t.Fatalf("approved-after-prompt should pass: %v", err)
	}
}

func TestEnsure_AllowNewPolicyAndOffMode(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if err := s.Approve("mcp:srv", capsV1); err != nil {
		t.Fatal(err)
	}
	if err := s.Ensure(ctx, "mcp:srv", capsV2, Policy{Mode: ModeAllowNew}); err != nil {
		t.Fatalf("allow-new should approve change: %v", err)
	}
	// ModeOff never records and never blocks.
	other := []string{"tool:new=other"}
	if err := s.Ensure(ctx, "mcp:other", other, Policy{Mode: ModeOff}); err != nil {
		t.Fatalf("off mode: %v", err)
	}
	st, _, _, _ := s.Check("mcp:other", other)
	if st != StatusNew {
		t.Fatalf("off mode must not record, status=%s", st)
	}
}

func TestHash_IsCanonical(t *testing.T) {
	a := Hash([]string{" b ", "a", "b", ""})
	b := Hash([]string{"a", "b"})
	if a != b {
		t.Fatalf("hash should be order/space/dup-insensitive: %s vs %s", a, b)
	}
	if Hash(capsV1) == Hash(capsV2) {
		t.Fatal("different capability sets must hash differently")
	}
}
