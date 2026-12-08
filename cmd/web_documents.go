package cmd

import (
	"github.com/GrayCodeAI/reflect/internal/daemon"
	"github.com/GrayCodeAI/reflect/internal/harness/document"
)

func browserDocumentProvider() document.Provider {
	plan, err := activeHarnessPlan()
	if err != nil || !plan.Enabled("document.preview") {
		return nil
	}
	name := plan.Choice("document.preview")
	if name == "document.local" {
		return daemon.LocalDocumentPreview
	}
	if c := nativeRegistry.Load(); c != nil {
		return c.definitions[name].Document
	}
	return nil
}
