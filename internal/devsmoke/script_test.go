package devsmoke

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func bash() string {
	if runtime.GOOS == "windows" {
		candidates := []string{
			`C:\Program Files\Git\bin\bash.exe`,
			`C:\Program Files (x86)\Git\bin\bash.exe`,
		}
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				return c
			}
		}
	}
	return "bash"
}

func TestDevSmokeSelftest(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, "scripts", "dev-smoke_selftest.sh")
	cmd := exec.Command(bash(), script)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil {
		t.Fatalf("selftest: %v\n%s", err, text)
	}
	if !strings.Contains(text, "dev-smoke selftest ok") {
		t.Fatalf("missing ok line: %s", text)
	}
	for _, leak := range []string{"192.168", "http://", "7999", "dev-smoke.sh"} {
		if strings.Contains(text, leak) {
			t.Fatalf("selftest output leaked %q: %s", leak, text)
		}
	}
}

func TestDevSmokeUsageWithoutArgs(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, "scripts", "dev-smoke.sh")
	cmd := exec.Command(bash(), script)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err == nil {
		t.Fatal("expected non-zero exit without args")
	}
	for _, leak := range []string{"http://", "127.0.0.1", "7999", "localhost"} {
		if strings.Contains(text, leak) {
			t.Fatalf("usage leaked %q: %s", leak, text)
		}
	}
	if !strings.Contains(text, "two arguments") {
		t.Fatalf("usage missing guidance: %s", text)
	}
}
