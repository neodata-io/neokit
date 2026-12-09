package safe_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/neodata-io/neokit/safe"
)

// A dashboard asks several sources at once; a failing or slow one is absent
// from the answer instead of blanking or delaying the rest.
func ExampleAll() {
	sources := []string{"weather", "calendar", "transit"}

	results, ok := safe.All(context.Background(), sources, 2*time.Second, "dashboard",
		func(ctx context.Context, name string) (string, error) {
			if name == "calendar" {
				return "", errors.New("calendar is down")
			}
			return name + " ok", nil
		})

	for i, name := range sources {
		fmt.Printf("%s ok=%v %q\n", name, ok[i], results[i])
	}
	// Output:
	// weather ok=true "weather ok"
	// calendar ok=false ""
	// transit ok=true "transit ok"
}
