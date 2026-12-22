package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// The user's deny rules, sandbox and limits are unknown while their settings
// file has a typo, so no session may start without them.
func TestNoSessionWithoutTheUsersRules(t *testing.T) {
	config := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", config)
	if err := os.WriteFile(filepath.Join(config, "settings.json"), []byte(`{"disallowedTools": ["Bash(rm *)"],}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sess := engine.NewSessionWithClient(engine.OfflineChatClient(), "offline", "diagnostic", "", tool.NewRegistry(), false)
	err := configureSessionStartup(sess, reflectconfig.LoadSettings())
	if err == nil || !strings.Contains(err.Error(), "settings.json") {
		t.Fatalf("the session starts without the user's rules (err = %v)", err)
	}
}
