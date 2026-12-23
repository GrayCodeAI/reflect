package branching

import (
	"os"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/catalogtest"
)

func TestMain(m *testing.M) {
	cleanup := catalogtest.InstallGlobal()
	code := m.Run()
	cleanup()
	os.Exit(code)
}
