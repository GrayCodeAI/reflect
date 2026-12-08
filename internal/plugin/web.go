package plugin

import (
	"fmt"
	"strings"
)

// WebCard is a declarative browser contribution. Draft is inserted in the
// composer only after a click. Sending it remains a separate user action.
type WebCard struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Draft string `json:"draft,omitempty"`
}

func validateWebCards(m *ManifestV2) error {
	for index, card := range m.WebCards {
		if strings.TrimSpace(card.Title) == "" || (strings.TrimSpace(card.Body) == "" && strings.TrimSpace(card.Draft) == "") {
			return fmt.Errorf("plugin %q web_cards[%d] requires a title and a body or draft", m.Name, index)
		}
	}
	return nil
}

// WebPackage is the public, browser-safe projection of an active installation.
type WebPackage struct {
	Name    string    `json:"name"`
	Version string    `json:"version"`
	Scope   Scope     `json:"scope"`
	Cards   []WebCard `json:"cards,omitempty"`
}

// ActiveWebPackages reads metadata from active packages in the visible scope.
// Project trust, dependency state, and shadowing use the same resolver as tools.
func ActiveWebPackages(cwd string, includeCards bool) ([]WebPackage, error) {
	packages, err := installedPackages(cwd)
	if err != nil {
		return nil, err
	}
	out := make([]WebPackage, 0, len(packages))
	for _, p := range packages {
		if p.state != StateActive {
			continue
		}
		m := p.manifest
		row := WebPackage{Name: m.Name, Version: m.Version, Scope: p.scope}
		if includeCards && len(m.WebCards) > 0 {
			if err := checkDependencies(p, packages); err != nil {
				return nil, err
			}
			if err := validateWebCards(m); err != nil {
				return nil, err
			}
			row.Cards = m.WebCards
		}
		out = append(out, row)
	}
	return out, nil
}
