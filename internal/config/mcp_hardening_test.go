package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMCPServerConfig_HardeningFieldsSnakeAndCamel(t *testing.T) {
	var snake MCPServerConfig
	if err := json.Unmarshal([]byte(`{"name":"s","command":"c","include_tools":["a"],"exclude_tools":["b"],"timeout_seconds":42,"approval_category":"execute"}`), &snake); err != nil {
		t.Fatal(err)
	}
	if len(snake.IncludeTools) != 1 || snake.IncludeTools[0] != "a" || len(snake.ExcludeTools) != 1 || snake.TimeoutSeconds != 42 || snake.ApprovalCategory != "execute" {
		t.Fatalf("snake fields: %+v", snake)
	}
	var camel MCPServerConfig
	if err := json.Unmarshal([]byte(`{"name":"s","command":"c","includeTools":["x"],"excludeTools":["y"],"timeoutSeconds":7,"approvalCategory":"network","clientId":"cid"}`), &camel); err != nil {
		t.Fatal(err)
	}
	if len(camel.IncludeTools) != 1 || camel.IncludeTools[0] != "x" || camel.TimeoutSeconds != 7 || camel.ApprovalCategory != "network" || camel.ClientID != "cid" {
		t.Fatalf("camel fields: %+v", camel)
	}
}

func TestValidateSettings_MCPHardening(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", dir)
	t.Setenv("RELAY_CONFIG_DIR", dir)

	bad := Settings{MCPServers: []MCPServerConfig{
		{Name: "neg", Command: "c", TimeoutSeconds: -1},
		{Name: "big", Command: "c", TimeoutSeconds: 601},
		{Name: "cat", Command: "c", ApprovalCategory: "yolo"},
	}}
	res := ValidateSettings(bad)
	if res.Valid {
		t.Fatal("invalid MCP hardening fields must fail validation")
	}
	for _, want := range []string{"neg", "big", "cat"} {
		if !strings.Contains(res.Error(), want) {
			t.Fatalf("validation error should mention %q: %s", want, res.Error())
		}
	}

	good := Settings{MCPServers: []MCPServerConfig{
		{Name: "ok", Command: "c", TimeoutSeconds: 30, ApprovalCategory: "read-only", IncludeTools: []string{"a"}},
	}}
	if res := ValidateSettings(good); !res.Valid {
		t.Fatalf("valid MCP hardening fields rejected: %s", res.Error())
	}
}
