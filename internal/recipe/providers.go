// Package recipe also provides declarative provider configuration.
// This file implements YAML-based provider definitions compatible with relay.
package recipe

// ProviderConfig defines an LLM provider declaratively via YAML.
type ProviderConfig struct {
	Name        string            `yaml:"name"`
	DisplayName string            `yaml:"display_name"`
	BaseURL     string            `yaml:"base_url"`
	AuthType    string            `yaml:"auth_type"` // "api_key", "oauth", "none"
	AuthHeader  string            `yaml:"auth_header"`
	AuthPrefix  string            `yaml:"auth_prefix"`
	EnvKey      string            `yaml:"env_key"`
	Models      []ModelDef        `yaml:"models"`
	Format      string            `yaml:"format"` // "openai", "anthropic", "google"
	Headers     map[string]string `yaml:"headers"`
}

// ModelDef defines a model available from a provider.
type ModelDef struct {
	ID          string  `yaml:"id"`
	DisplayName string  `yaml:"display_name"`
	MaxTokens   int     `yaml:"max_tokens"`
	InputPrice  float64 `yaml:"input_price"`
	OutputPrice float64 `yaml:"output_price"`
}
