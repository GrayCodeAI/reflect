package plugin

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	reflectenv "github.com/GrayCodeAI/reflect/internal/env"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Env vars exported to plugin hooks and child processes (Year 0 PACK-04).
const (
	EnvPluginRoot = "REFLECT_PLUGIN_ROOT"
	EnvPluginData = "REFLECT_PLUGIN_DATA"
	EnvPluginName = "REFLECT_PLUGIN_NAME"
)

// PluginDataDir returns the durable data directory for a plugin.
func PluginDataDir(pluginName string) string {
	return filepath.Join(storage.StateDir(), "plugin-data", pluginName)
}

func ensurePluginDataDir(pluginRoot, pluginName string) string {
	data := PluginDataDir(pluginName)
	_ = os.MkdirAll(data, 0o700)
	return data
}

// pluginHookEnv builds the environment for a plugin subprocess: only the
// extension allowlist is inherited from the parent (never provider keys or
// other REFLECT_* control variables), plus this plugin's own REFLECT_PLUGIN_*
// variables and payload-derived REFLECT_<KEY> inputs for the hook.
func pluginHookEnv(pluginRoot, pluginName string, data map[string]interface{}) []string {
	env := reflectenv.ExtensionEnv()
	dataDir := ensurePluginDataDir(pluginRoot, pluginName)
	env = append(
		env,
		EnvPluginRoot+"="+pluginRoot,
		EnvPluginData+"="+dataDir,
		EnvPluginName+"="+pluginName,
	)
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, fmt.Sprintf("%s=%v", pluginHookEnvKey(k), data[k]))
	}
	return env
}
