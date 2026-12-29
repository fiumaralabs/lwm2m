package postgres_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestJobsContractWithoutDSN(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestJobsContract$", "-test.v")
	for _, env := range os.Environ() {
		if !strings.HasPrefix(env, "LWM2M_POSTGRES_TEST_DSN=") {
			cmd.Env = append(cmd.Env, env)
		}
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("jobs contract without DSN failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "--- SKIP: TestJobsContract") {
		t.Fatalf("jobs contract did not skip without DSN:\n%s", output)
	}
}
