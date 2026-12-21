package cmd

import (
	"context"

	"github.com/GrayCodeAI/reflect/internal/packages"
)

// installPackage installs a Pi-style package (local path, git URL, or npm
// specifier) and links its declared contents into the standard discovery
// directories. It is a thin wrapper over internal/packages.
func installPackage(ctx context.Context, spec string) (packages.InstalledPackage, error) {
	p, err := packages.Install(ctx, spec)
	if err != nil {
		return packages.InstalledPackage{}, err
	}
	if err := p.Link(); err != nil {
		return p, err
	}
	return p, nil
}

func removePackage(name string) error {
	return packages.Uninstall(name)
}
