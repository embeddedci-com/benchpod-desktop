// Package ci holds the pinned sibling commits CI builds against; this test keeps the pins real.
package ci

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSiblingPinIsACommit(t *testing.T) {
	if !regexp.MustCompile(`(?m)^benchpod-ui embeddedci-com/benchpod-ui [0-9a-f]{40}$`).MatchString(read(t, "siblings.txt")) {
		t.Fatal("ci/siblings.txt pins no benchpod-ui commit")
	}
}

// Every checkout of another repository in a workflow names a ref: without one it takes that
// repository's main on the day of the build, so a release is not reproducible.
func TestWorkflowsPinOtherRepositories(t *testing.T) {
	files, _ := filepath.Glob("../.github/workflows/*.yml")
	if len(files) == 0 {
		t.Fatal("no workflows found")
	}
	ui := 0
	for _, f := range files {
		for _, step := range regexp.MustCompile(`(?m)^      - `).Split(read(t, f), -1) {
			if !strings.Contains(step, "actions/checkout@") {
				continue
			}
			isUI := strings.Contains(step, "repository: embeddedci-com/benchpod-ui")
			if isUI {
				ui++
				if !strings.Contains(step, "ref: ${{ steps.siblings.outputs.benchpod-ui }}") {
					t.Errorf("%s checks out benchpod-ui without the pin in ci/siblings.txt", f)
				}
			}
			// The Homebrew tap is written to, not built from.
			if strings.Contains(step, "repository:") && !strings.Contains(step, "homebrew-tap") && !strings.Contains(step, "ref:") {
				t.Errorf("%s checks out another repository without a ref:\n%s", f, step)
			}
		}
	}
	if ui != 2 {
		t.Errorf("found %d benchpod-ui checkouts, want 2 (test.yml, release.yml)", ui)
	}
}

func TestBumpSiblings(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	pins := filepath.Join(t.TempDir(), "siblings.txt")
	if err := os.WriteFile(pins, []byte(read(t, "siblings.txt")), 0o600); err != nil {
		t.Fatal(err)
	}
	bump := func(arg string) error {
		cmd := exec.Command("sh", "../scripts/bump-siblings.sh", arg)
		cmd.Env = append(os.Environ(), "SIBLINGS_FILE="+pins)
		return cmd.Run()
	}
	before := read(t, pins)
	if bump("main") == nil || read(t, pins) != before {
		t.Error("a branch name was accepted as a pin")
	}
	sha := strings.Repeat("a1", 20)
	if err := bump(sha); err != nil {
		t.Fatal(err)
	}
	after := read(t, pins)
	if !strings.HasSuffix(after, "\nbenchpod-ui embeddedci-com/benchpod-ui "+sha+"\n") {
		t.Errorf("the pin did not move:\n%s", after)
	}
	if strings.Count(after, "\n") != strings.Count(before, "\n") {
		t.Error("the bump changed other lines")
	}
}
