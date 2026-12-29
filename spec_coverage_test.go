package lwm2m_test

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestSpecCoverage ties the spec to the tests. Every requirement ID defined in
// spec/standards.md and spec/standards-1.2.md must be claimed by at least one
// test through a comment of the form
//
//	// Proves: REG-04, SEC-06
//
// Every other ID is in exactly one of three lists:
//   - spec/coverage-pending.txt: not yet proven, work still to do.
//   - spec/coverage-informative.txt: no implementable server behaviour
//     (meta-text, deployment advice), each with a written reason.
//   - spec/coverage-unsupported.txt: deliberately not supported, each with
//     a written reason.
//
// The test fails when an ID is neither proven nor listed, is listed twice,
// or is proven and still listed; when an informative or unsupported entry
// has no reason; and when a list or a test names an unknown ID. An empty
// coverage-pending.txt means no work is waiting, not full support: read
// coverage-unsupported.txt for what is missing.
func TestSpecCoverage(t *testing.T) {
	defined := specIDs(t)
	pending := readCoverageList(t, pendingFile)
	informative := readCoverageList(t, informativeFile)
	unsupported := readCoverageList(t, unsupportedFile)

	for _, p := range coverageProblems(defined, provenIDs(t), pending, informative, unsupported) {
		t.Error(p)
	}
	listed := len(pending.ids) + len(informative.ids) + len(unsupported.ids)
	t.Logf("requirements: %d defined, %d proven, %d informative, %d unsupported, %d pending",
		len(defined), len(defined)-listed, len(informative.ids), len(unsupported.ids), len(pending.ids))
}

// TestSpecCoverageFilesNeedReasons checks the settings of the real files: an
// entry without a reason is a problem in all of them except pending.
func TestSpecCoverageFilesNeedReasons(t *testing.T) {
	for file, want := range map[coverageFile]bool{pendingFile: false, informativeFile: true, unsupportedFile: true} {
		if got := len(parseCoverageList(file.path, file.reasoned, []string{"A-01"}).problems) == 1; got != want {
			t.Errorf("%s: missing reason reported = %v, want %v", file.path, got, want)
		}
	}
}

// TestSpecCoverageRules feeds the coverage check a fixture spec with one
// requirement, A-01, that is wrong in one way per case.
func TestSpecCoverageRules(t *testing.T) {
	defined := map[string]bool{"A-01": true}
	yes, no := map[string]bool{"A-01": true}, map[string]bool{}
	list := func(file string, reasoned bool, lines ...string) coverageList {
		return parseCoverageList(file, reasoned, lines)
	}
	for _, c := range []struct {
		name   string
		proven map[string]bool
		lists  []coverageList
		want   string // substring of the only problem; empty = no problem
	}{
		{"proven", yes, nil, ""},
		{"unsupported with reason", no, []coverageList{list("unsupported", true, "# note", "", "A-01 no RFC 7250")}, ""},
		{"pending needs no reason", no, []coverageList{list("pending", false, "A-01")}, ""},
		{"nowhere", no, nil, "A-01 has no proving test and is in no coverage list"},
		{"unsupported without reason", no, []coverageList{list("unsupported", true, "A-01 ")}, "unsupported: A-01 has no reason"},
		{"unsupported but proven", yes, []coverageList{list("unsupported", true, "A-01 no RFC 7250")}, "unsupported: A-01 is proven, remove it"},
		{"unsupported unknown", yes, []coverageList{list("unsupported", true, "B-01 no RFC 7250")}, "unsupported: unknown requirement B-01"},
		{"informative with reason", no, []coverageList{list("informative", true, "A-01 meta-text")}, ""},
		{"informative without reason", no, []coverageList{list("informative", true, "A-01")}, "informative: A-01 has no reason"},
		{"informative but proven", yes, []coverageList{list("informative", true, "A-01 meta-text")}, "informative: A-01 is proven, remove it"},
		{"twice in one list", no, []coverageList{list("informative", true, "A-01 meta-text", "A-01 other text")}, "informative: A-01 is listed twice"},
		{"in two lists", no, []coverageList{list("pending", false, "A-01"), list("unsupported", true, "A-01 no RFC 7250")}, "A-01 is in both pending and unsupported"},
		{"test claims unknown", map[string]bool{"A-01": true, "B-01": true}, nil, "a test claims unknown requirement B-01"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := coverageProblems(defined, c.proven, c.lists...)
			if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)) {
				t.Errorf("problems %q, want %q", got, c.want)
			}
		})
	}
}

var (
	specRowRE = regexp.MustCompile(`^\|\s*([A-Z][A-Z0-9]*-\d+[a-z]?)\s*\|`)
	provesRE  = regexp.MustCompile(`//\s*Proves:\s*(.+)$`)
	idRE      = regexp.MustCompile(`[A-Z][A-Z0-9]*-\d+[a-z]?`)
)

func specIDs(t *testing.T) map[string]bool {
	ids := map[string]bool{}
	for _, f := range []string{"spec/standards.md", "spec/standards-1.2.md"} {
		eachLine(t, f, func(line string) {
			if m := specRowRE.FindStringSubmatch(line); m != nil && !strings.HasPrefix(m[1], "A-") {
				ids[m[1]] = true
			}
		})
	}
	if len(ids) == 0 {
		t.Fatal("no requirement IDs found in spec")
	}
	return ids
}

func provenIDs(t *testing.T) map[string]bool {
	ids := map[string]bool{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "spec" || strings.HasPrefix(d.Name(), ".")) && path != "." {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, "_test.go") && path != "spec_coverage_test.go" {
			eachLine(t, path, func(line string) {
				if m := provesRE.FindStringSubmatch(line); m != nil {
					for _, id := range idRE.FindAllString(m[1], -1) {
						ids[id] = true
					}
				}
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// coverageFile is one of the spec/coverage-*.txt files; with reasoned set,
// every entry must have a reason.
type coverageFile struct {
	path     string
	reasoned bool
}

var (
	pendingFile     = coverageFile{"spec/coverage-pending.txt", false}
	informativeFile = coverageFile{"spec/coverage-informative.txt", true}
	unsupportedFile = coverageFile{"spec/coverage-unsupported.txt", true}
)

// coverageList is the parsed content of a coverageFile.
type coverageList struct {
	file     string
	ids      map[string]bool
	problems []string // entries listed twice or without a required reason
}

func readCoverageList(t *testing.T, f coverageFile) coverageList {
	var lines []string
	eachLine(t, f.path, func(line string) { lines = append(lines, line) })
	return parseCoverageList(f.path, f.reasoned, lines)
}

// parseCoverageList reads "ID reason..." lines. An ID listed twice is a
// problem and, with reasoned set, so is an entry without a reason.
func parseCoverageList(file string, reasoned bool, lines []string) coverageList {
	l := coverageList{file: file, ids: map[string]bool{}}
	for _, line := range lines {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if l.ids[f[0]] {
			l.problems = append(l.problems, file+": "+f[0]+" is listed twice")
		}
		l.ids[f[0]] = true
		if reasoned && len(f) == 1 {
			l.problems = append(l.problems, file+": "+f[0]+" has no reason")
		}
	}
	return l
}

// coverageProblems checks that every defined ID is either proven or in
// exactly one list, and that nothing names an unknown ID.
func coverageProblems(defined, proven map[string]bool, lists ...coverageList) []string {
	var out []string
	for id := range proven {
		if !defined[id] {
			out = append(out, "a test claims unknown requirement "+id)
		}
	}
	listedIn := map[string]string{}
	for _, l := range lists {
		out = append(out, l.problems...)
		for id := range l.ids {
			switch {
			case !defined[id]:
				out = append(out, l.file+": unknown requirement "+id)
			case proven[id]:
				out = append(out, l.file+": "+id+" is proven, remove it")
			case listedIn[id] != "":
				out = append(out, id+" is in both "+listedIn[id]+" and "+l.file)
			}
			listedIn[id] = l.file
		}
	}
	for id := range defined {
		if !proven[id] && listedIn[id] == "" {
			out = append(out, id+" has no proving test and is in no coverage list")
		}
	}
	sort.Strings(out)
	return out
}

func eachLine(t *testing.T, path string, fn func(string)) {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		fn(sc.Text())
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
}
