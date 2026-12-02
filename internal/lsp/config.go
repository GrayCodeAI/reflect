// Package lsp provides a Language Server Protocol client for reflect.
// It manages LSP server subprocesses with refcounted connection pooling,
// idle reaping, and typed crash recovery.
package lsp

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/trust"
)

// ServerConfig defines how to launch a language server for a given language.
type ServerConfig struct {
	Command    string            `json:"command"`
	Args       []string          `json:"args,omitempty"`
	Extensions []string          `json:"extensions"`
	Env        map[string]string `json:"env,omitempty"`
}

// LSPConfig holds all configured language servers.
type LSPConfig struct {
	Servers map[string]ServerConfig `json:"lsp"`
}

// LoadConfig creates a session-owned configuration. Trusted project definitions
// take precedence over the user's server definitions and built-in defaults.
func LoadConfig(projectDir string) *LSPConfig {
	cfg := &LSPConfig{Servers: make(map[string]ServerConfig)}
	loadConfigFile(filepath.Join(storage.StateDir(), "lsp.json"), cfg)
	if projectDir != "" && trust.AllowProjectAutomation(projectDir) == nil {
		if root, err := os.OpenRoot(projectDir); err == nil {
			const relative = ".agents/lsp.json"
			data, err := root.ReadFile(relative)
			_ = root.Close()
			if err == nil {
				mergeConfigFile(filepath.Join(projectDir, relative), data, cfg)
			}
		}
	}
	applyDefaults(cfg)
	return cfg
}

func loadConfigFile(path string, cfg *LSPConfig) {
	data, err := os.ReadFile(path) // #nosec G304 -- path is an internal LSP config location, not external untrusted input
	if err != nil {
		return // file not found is fine
	}
	mergeConfigFile(path, data, cfg)
}

func mergeConfigFile(path string, data []byte, cfg *LSPConfig) {
	var loaded LSPConfig
	if err := json.Unmarshal(data, &loaded); err != nil {
		slog.Warn("lsp: failed to parse config", "path", path, "error", err)
		return
	}
	for lang, server := range loaded.Servers {
		cfg.Servers[lang] = server
	}
}

func applyDefaults(cfg *LSPConfig) {
	defaults := map[string]ServerConfig{
		"go": {
			Command:    "gopls",
			Extensions: []string{".go"},
		},
		"typescript": {
			Command:    "typescript-language-server",
			Args:       []string{"--stdio"},
			Extensions: []string{".ts", ".tsx", ".js", ".jsx"},
		},
		"python": {
			Command:    "pylsp",
			Extensions: []string{".py"},
		},
		"rust": {
			Command:    "rust-analyzer",
			Extensions: []string{".rs"},
		},
	}
	for lang, def := range defaults {
		if _, exists := cfg.Servers[lang]; !exists {
			cfg.Servers[lang] = def
		}
	}
}

// LanguageForExtension returns the language name for a file extension,
// or empty string if no LSP server is configured for that extension.
func (c *LSPConfig) LanguageForExtension(ext string) string {
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	for lang, server := range c.Servers {
		for _, e := range server.Extensions {
			if strings.EqualFold(e, ext) {
				return lang
			}
		}
	}
	return ""
}

// ServerForFile returns the language and server config for a file path.
func (c *LSPConfig) ServerForFile(filePath string) (string, ServerConfig, bool) {
	ext := strings.ToLower(filepath.Ext(filePath))
	lang := c.LanguageForExtension(ext)
	if lang == "" {
		return "", ServerConfig{}, false
	}
	server, ok := c.Servers[lang]
	return lang, server, ok
}
