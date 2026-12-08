package engine

// RepoRelation defines how a related repo connects to the current one.
type RepoRelation struct {
	Path     string `yaml:"path"`
	Relation string `yaml:"relation"` // "dependency", "types", "service", "shared"
}

// MultiRepoConfig is loaded from .agents/repos.yaml.
type MultiRepoConfig struct {
	Repos []RepoRelation `yaml:"repos"`
}

// MultiRepoContext loads and manages cross-repo context.
type MultiRepoContext struct {
	Config  MultiRepoConfig
	BaseDir string
}
