package tests

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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

func TestHygieneScriptCatchesCustomPIISecrets(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test path")
	}
	srcScript := filepath.Join(filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..")), "scripts", "check-no-pii-secrets.sh")
	scriptBytes, err := os.ReadFile(srcScript)
	if err != nil {
		t.Fatalf("read hygiene script: %v", err)
	}

	tmpRepo := t.TempDir()
	dstScriptDir := filepath.Join(tmpRepo, "scripts")
	if err := os.MkdirAll(dstScriptDir, 0o755); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}
	dstScript := filepath.Join(dstScriptDir, "check-no-pii-secrets.sh")
	if err := os.WriteFile(dstScript, scriptBytes, 0o755); err != nil {
		t.Fatalf("write hygiene script: %v", err)
	}

	gitInit := exec.Command("git", "init")
	gitInit.Dir = tmpRepo
	if out, err := gitInit.CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v\n%s", err, string(out))
	}

	env := append(os.Environ(),
		"PII_USERS=syntheticuseralpha,syntheticuserbeta",
		"PII_HOSTS=synthetichost-01,internalcorp",
		"PII_IPS=198.18.42.,198.18.99.7",
		"PII_GUARD_ENV_FILE=/nonexistent",
	)

	runCheck := func() (string, error) {
		cmd := exec.Command(dstScript)
		cmd.Dir = tmpRepo
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Clean repo should pass and report all 6 custom secret patterns enforced.
	if err := os.WriteFile(filepath.Join(tmpRepo, "clean.txt"), []byte("hello world /home/runner/work\n"), 0o644); err != nil {
		t.Fatalf("write clean.txt: %v", err)
	}
	out, err := runCheck()
	if err != nil {
		t.Fatalf("expected clean repo to pass, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "6 custom PII secret patterns enforced") {
		t.Fatalf("expected 6 custom rules enforced, got: %s", out)
	}

	// Dirty repo should fail without leaking the secret host/IP values in stdout/stderr.
	dirty := "host=synthetichost-01\nip=198.18.42.19\npath=" + "/ho" + "me/randomperson/notes\n"
	if err := os.WriteFile(filepath.Join(tmpRepo, "dirty.txt"), []byte(dirty), 0o644); err != nil {
		t.Fatalf("write dirty.txt: %v", err)
	}
	out, err = runCheck()
	if err == nil {
		t.Fatalf("expected dirty repo to fail, got success:\n%s", out)
	}
	if strings.Contains(out, "synthetichost-01") || strings.Contains(out, "198.18.42.19") {
		t.Fatalf("hygiene script leaked custom secret token in output:\n%s", out)
	}
	for _, want := range []string{"User home directory path", "PII_HOSTS secret pattern #1", "PII_IPS secret pattern #1", "dirty.txt:1", "dirty.txt:2"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected output to contain %q, got:\n%s", want, out)
		}
	}
}
