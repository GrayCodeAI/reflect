package cmd

import (
	"testing"
)

func TestRegressionGHAWorkflowDispatchPrompt(t *testing.T) {
	env := map[string]string{
		"GITHUB_ACTIONS":    "true",
		"GITHUB_EVENT_NAME": "workflow_dispatch",
		"GITHUB_EVENT_PATH": "/tmp/event.json",
	}
	payload := `{"inputs":{"prompt":"summarize the PR"}}`
	gha := detectGitHubActions(envFunc(env), fileFunc(payload))
	if !gha.Active {
		t.Fatal("expected active")
	}
	if gha.Mode != GHAModeAutomation {
		t.Errorf("mode = %q", gha.Mode)
	}
	if gha.Prompt != "summarize the PR" {
		t.Errorf("prompt = %q", gha.Prompt)
	}
}

func TestRegressionGHAPullRequestPrompt(t *testing.T) {
	env := map[string]string{
		"GITHUB_ACTIONS":    "true",
		"GITHUB_EVENT_NAME": "pull_request",
		"GITHUB_EVENT_PATH": "/tmp/event.json",
	}
	payload := `{"pull_request":{"title":"Fix bug","body":"details here","author_association":"MEMBER"}}`
	gha := detectGitHubActions(envFunc(env), fileFunc(payload))
	if gha.Prompt != "Fix bug\n\ndetails here" {
		t.Errorf("prompt = %q", gha.Prompt)
	}
	if !gha.Trusted {
		t.Error("expected trusted")
	}
}
