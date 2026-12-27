package tests

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestNoPIIOrSecrets(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test path")
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), ".."))
	script := filepath.Join(repoRoot, "scripts", "check-no-pii-secrets.sh")
	cmd := exec.Command(script)
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hygiene script failed: %v\n%s", err, string(out))
	}
	t.Log(string(out))
}
