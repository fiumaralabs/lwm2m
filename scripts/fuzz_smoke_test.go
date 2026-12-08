package scripts

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestFuzzSmokeFailureAndExclusions(t *testing.T) {
	root := t.TempDir()
	script, err := os.ReadFile("fuzz-smoke.sh")
	if err != nil {
		t.Fatal(err)
	}
	helper, err := os.ReadFile("fuzzlist/main.go")
	if err != nil {
		t.Fatal(err)
	}
	goBinary, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.mod":                     "module fixture\n\ngo 1.23\n",
		"scripts/fuzzlist/main.go":   string(helper),
		"scripts/fuzz-smoke.sh":      string(script),
		"a/a_test.go":                "package a\nimport \"testing\"\nfunc  FuzzFail(f *testing.F) {}\nfunc FuzzPass(f *testing.F) {}\n",
		".worktrees/other/x_test.go": "package x\nfunc FuzzExcluded(f *testing.F) {}\n",
		"vendor/x_test.go":           "package x\nfunc FuzzVendor(f *testing.F) {}\n",
		"bin/go":                     fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = run ]; then exec %q \"$@\"; fi\ncase \"$*\" in *FuzzFail*) exit 1;; *) exit 0;; esac\n", goBinary),
	}
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(filepath.Join(root, "scripts/fuzz-smoke.sh"))
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), "FUZZTIME=2s")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected nonzero exit from failing target")
	}
	for _, s := range []string{"FAIL ./a FuzzFail", "PASS ./a FuzzPass", "2 total, 1 passed, 1 failed"} {
		if !strings.Contains(string(output), s) {
			t.Fatalf("missing %q in %s", s, output)
		}
	}
	if strings.Contains(string(output), "Excluded") || strings.Contains(string(output), "Vendor") {
		t.Fatalf("excluded targets ran: %s", output)
	}
}

func TestFuzzSmokeDiscovery(t *testing.T) {
	list := exec.Command("go", "list", "./...")
	list.Dir = ".."
	raw, err := list.CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, raw)
	}
	const module = "github.com/fiumaralabs/lwm2m"
	var want []string
	for _, importPath := range strings.Fields(string(raw)) {
		pkg := "." + strings.TrimPrefix(importPath, module)
		cmd := exec.Command("go", "test", importPath, "-list", "^Fuzz")
		cmd.Dir = ".."
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go test -list %s: %v\n%s", importPath, err, output)
		}
		for _, line := range strings.Split(string(output), "\n") {
			if strings.HasPrefix(line, "Fuzz") {
				want = append(want, pkg+" "+line)
			}
		}
	}
	cmd := exec.Command("./fuzz-smoke.sh", "--list")
	gotRaw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fuzz smoke discovery: %v\n%s", err, gotRaw)
	}
	got := strings.Split(strings.TrimSpace(string(gotRaw)), "\n")
	sort.Strings(want)
	sort.Strings(got)
	if strings.Join(want, "\n") != strings.Join(got, "\n") {
		t.Fatalf("discovery mismatch: got %d targets, want %d\ngot: %v\nwant: %v", len(got), len(want), got, want)
	}
}
