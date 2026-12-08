package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	files := map[string]string{
		"scripts/fuzz-smoke.sh":      string(script),
		"a/a_test.go":                "func  FuzzFail(f *testing.F) {}\nfunc FuzzPass(f *testing.F) {}\n",
		".worktrees/other/x_test.go": "func FuzzExcluded(f *testing.F) {}\n",
		"vendor/x_test.go":           "func FuzzVendor(f *testing.F) {}\n",
		"bin/go":                     "#!/bin/sh\ncase \"$*\" in *FuzzFail*) exit 1;; *) exit 0;; esac\n",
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
	git := exec.Command("git", "grep", "-n", "^func Fuzz", "--", "*_test.go")
	git.Dir = ".."
	raw, err := git.Output()
	if err != nil {
		t.Fatalf("git grep: %v", err)
	}
	re := regexp.MustCompile(`^([^:]+):[0-9]+:func (Fuzz[[:alnum:]_]+)\(`)
	var want []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		m := re.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("unrecognized fuzz declaration: %s", line)
		}
		pkg := "."
		if i := strings.LastIndex(m[1], "/"); i >= 0 {
			pkg = "./" + m[1][:i]
		}
		want = append(want, pkg+" "+m[2])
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
