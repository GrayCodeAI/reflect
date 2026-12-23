package routing

import (
	"cmp"
	"context"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
)

// Role identifies the purpose of a model within a Reflect multi-model workflow.
type Role string

const (
	RolePlanner  Role = "planner"
	RoleExplorer Role = "explorer"
	RoleCoder    Role = "coder"
	RoleReviewer Role = "reviewer"
	RoleCommit   Role = "commit"
)

type ModelRoles struct {
	Planner  string `json:"planner,omitempty"`
	Explorer string `json:"explorer,omitempty"`
	Coder    string `json:"coder,omitempty"`
	Reviewer string `json:"reviewer,omitempty"`
	Commit   string `json:"commit,omitempty"`
}

// DefaultRoles are the models of a session that uses model at provider: model
// itself, and an economical one for exploring and summaries.
func DefaultRoles(provider, model string) ModelRoles {
	model = strings.TrimSpace(model)
	small := gateway.EconomicalModel(context.Background(), provider, model)
	return ModelRoles{Planner: model, Explorer: small, Coder: model, Reviewer: model, Commit: small}
}

// Or returns r with the models of other where r names none.
func (r ModelRoles) Or(other ModelRoles) ModelRoles {
	return ModelRoles{
		Planner: cmp.Or(r.Planner, other.Planner), Explorer: cmp.Or(r.Explorer, other.Explorer), Coder: cmp.Or(r.Coder, other.Coder),
		Reviewer: cmp.Or(r.Reviewer, other.Reviewer), Commit: cmp.Or(r.Commit, other.Commit),
	}
}

func (r ModelRoles) ModelForRole(role Role) string {
	var model string
	switch role {
	case RolePlanner:
		model = r.Planner
	case RoleExplorer:
		model = r.Explorer
	case RoleCoder:
		model = r.Coder
	case RoleReviewer:
		model = r.Reviewer
	case RoleCommit:
		model = r.Commit
	}
	if model = strings.TrimSpace(model); model != "" {
		return model
	}
	if coder := strings.TrimSpace(r.Coder); coder != "" {
		return coder
	}
	return gateway.PrimaryModel(context.Background())
}

func CheapestForProvider(provider, fallback string) string {
	return gateway.PreferredModel(context.Background(), provider, gateway.ModelClassEconomical, fallback)
}
