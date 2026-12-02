package cmd

import (
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func installedHarnessTools(cwd string) ([]tool.Tool, error) {
	installed, err := plugin.InstalledTools(cwd)
	if err != nil {
		return nil, err
	}
	tools := make([]tool.Tool, 0, len(installed))
	for _, t := range installed {
		tools = append(tools, t)
	}
	return tools, nil
}
