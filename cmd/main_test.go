package cmd

import (
	"os"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/catalogtest"
	"github.com/GrayCodeAI/reflect/internal/testutil"
)

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) != "" {
		runAsCLI()
	}
	cleanupStorage, err := testutil.InstallHermeticStorage()
	if err != nil {
		os.Exit(1)
	}
	cleanup := catalogtest.InstallGlobal()
	code := m.Run()
	cleanup()
	cleanupStorage()
	os.Exit(code)
}
