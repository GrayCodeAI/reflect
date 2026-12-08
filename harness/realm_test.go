package harness_test

import (
	"context"
	"fmt"

	"github.com/GrayCodeAI/reflect/harness"
)

func ExampleServiceRuntime_MountRealm() {
	root, err := harness.MountServices(context.Background(), harness.ServiceSpec{
		ID: "language", Start: func(context.Context, *harness.ServiceScope) (any, error) { return "Go", nil },
	})
	if err != nil {
		panic(err)
	}
	defer func() { _ = root.Close() }()
	for _, agent := range []string{"reviewer", "writer"} {
		_, err := root.MountRealm(agent, []string{"language"}, harness.ServiceSpec{
			ID: "formatter", Requires: []string{"language"},
			Start: func(_ context.Context, scope *harness.ServiceScope) (any, error) {
				language, _ := harness.LookupService[string](scope, "language")
				fmt.Println(agent, language)
				return nil, nil
			},
		})
		if err != nil {
			panic(err)
		}
	}
	// Output:
	// reviewer Go
	// writer Go
}
