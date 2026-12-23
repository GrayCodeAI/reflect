package routing

import "testing"

func TestDefaultRoles(t *testing.T) {
	for _, c := range []struct{ provider, model, small string }{
		{"anthropic", "claude-opus-4-6", "claude-haiku-4-5-20251001"},
		{"anthropic", "claude-haiku-4-5-20251001", "claude-haiku-4-5-20251001"},
		// A provider that resells models: never one of another maker.
		{"openrouter", "openai/gpt-4o", "openai/gpt-4o-mini"},
		{"openrouter", "anthropic/claude-sonnet-4-6", "anthropic/claude-sonnet-4-6"},
		// Nothing is known about these.
		{"canopywave", "zai/glm-4.6", "zai/glm-4.6"},
		{"my_box", "my-custom-model", "my-custom-model"},
		{"", "", ""},
	} {
		want := ModelRoles{Planner: c.model, Explorer: c.small, Coder: c.model, Reviewer: c.model, Commit: c.small}
		if got := DefaultRoles(c.provider, c.model); got != want {
			t.Errorf("%s of %s: %+v, want %+v", c.model, c.provider, got, want)
		}
	}
}

func TestModelForRole(t *testing.T) {
	roles := ModelRoles{
		Planner:  "planner-model",
		Explorer: "explorer-model",
		Coder:    "coder-model",
		Reviewer: "reviewer-model",
		Commit:   "commit-model",
	}

	tests := []struct {
		role     Role
		expected string
	}{
		{RolePlanner, "planner-model"},
		{RoleExplorer, "explorer-model"},
		{RoleCoder, "coder-model"},
		{RoleReviewer, "reviewer-model"},
		{RoleCommit, "commit-model"},
	}
	for _, tt := range tests {
		got := roles.ModelForRole(tt.role)
		if got != tt.expected {
			t.Errorf("ModelForRole(%q) = %q, want %q", tt.role, got, tt.expected)
		}
	}
}

func TestModelForRoleFallback(t *testing.T) {
	// When a role field is empty, it should fall back to the Coder model.
	roles := ModelRoles{
		Coder: "primary-model",
	}

	if got := roles.ModelForRole(RolePlanner); got != "primary-model" {
		t.Errorf("empty Planner should fall back to Coder, got %q", got)
	}
	if got := roles.ModelForRole(RoleReviewer); got != "primary-model" {
		t.Errorf("empty Reviewer should fall back to Coder, got %q", got)
	}
	if got := roles.ModelForRole(RoleCommit); got != "primary-model" {
		t.Errorf("empty Commit should fall back to Coder, got %q", got)
	}
}

func TestModelForRoleUltimateFallback(t *testing.T) {
	// When even Coder is empty, fall back to whatever the catalog provides at runtime.
	roles := ModelRoles{}

	got := roles.ModelForRole(RolePlanner)
	if got == "" {
		t.Error("fully empty roles should fall back to a catalog model, got empty string")
	}
}

func TestModelForRoleUnknownRole(t *testing.T) {
	roles := ModelRoles{
		Coder: "primary",
	}
	// An undefined role should fall back to Coder.
	got := roles.ModelForRole(Role("unknown"))
	if got != "primary" {
		t.Errorf("unknown role should fall back to Coder, got %q", got)
	}
}
