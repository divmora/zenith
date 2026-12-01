//go:build linux

package policy

import (
	"os"
	"os/exec"
	"strconv"
	"testing"
)

// A command run as the same user can't read the environment of a hidden
// process. The test runs in a child (re-executing the test binary), so the
// test process itself stays dumpable.
func TestHideProcess(t *testing.T) {
	if os.Getenv("ZENITH_HIDE_CHILD") == "1" {
		if err := HideProcess(); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("cat", "/proc/"+strconv.Itoa(os.Getpid())+"/environ").CombinedOutput()
		if err == nil {
			t.Fatalf("read the hidden environment: %q", out)
		}
		return
	}
	if os.Geteuid() == 0 {
		t.Skip("root can read any process's environment")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHideProcess$", "-test.v")
	cmd.Env = append(os.Environ(), "ZENITH_HIDE_CHILD=1", "ZENITH_TEST_SECRET=s3cret")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
}
