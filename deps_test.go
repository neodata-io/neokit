package neokit_test

import (
	"os/exec"
	"strings"
	"testing"
)

// Packages stand alone: importing one of these must link no third-party code,
// directly or through another neokit package.
var standalone = []string{
	"apitoken", "buildinfo", "cache", "capset", "clock", "disk", "errs",
	"health", "jobs", "lifecycle", "netx", "pubsub", "safe", "session", "webpush",
}

func TestStandalonePackagesLinkNoThirdPartyCode(t *testing.T) {
	const module = "github.com/neodata-io/neokit"
	for _, pkg := range standalone {
		out, err := exec.Command("go", "list", "-deps",
			"-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./"+pkg).Output()
		if err != nil {
			t.Fatalf("go list %s: %v", pkg, err)
		}
		for dep := range strings.FieldsSeq(string(out)) {
			if dep != module && !strings.HasPrefix(dep, module+"/") {
				t.Errorf("%s links %s", pkg, dep)
			}
		}
	}
}
