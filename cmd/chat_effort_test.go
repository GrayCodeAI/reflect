package cmd

import "testing"

// Nothing reads these two settings, so nothing was changed.
func TestSettingCommandsReportWhatTheyDid(t *testing.T) {
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	for _, command := range []string{"/effort high", "/output-style concise"} {
		m := newTestChatModel()
		m.handleCommand(command)
		if last := m.messages[len(m.messages)-1]; last.role != "error" {
			t.Errorf("%s changed nothing and says %q", command, last.content)
		}
	}
}
