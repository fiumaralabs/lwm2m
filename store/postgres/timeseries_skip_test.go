package postgres_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestDeviceProfilesContractWithoutDSN(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestDeviceProfilesContract$", "-test.v")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "LWM2M_POSTGRES_TEST_DSN=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("contract without DSN failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "--- SKIP: TestDeviceProfilesContract ") {
		t.Fatalf("contract did not skip without DSN:\n%s", output)
	}
}

func TestTimeSeriesContractWithoutDSN(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestTimeSeriesContract$", "-test.v")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "LWM2M_POSTGRES_TEST_DSN=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("contract without DSN failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "--- SKIP: TestTimeSeriesContract ") {
		t.Fatalf("contract did not skip without DSN:\n%s", output)
	}
}
