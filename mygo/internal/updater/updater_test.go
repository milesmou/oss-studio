package updater

import (
	"context"
	"strings"
	"testing"
)

func TestCurrentVersionFallback(t *testing.T) {
	if got := CurrentVersion(); got == "" {
		t.Fatal("expected non-empty fallback version")
	}
}

func TestCheckReportsDisabledOutsidePackagedBuild(t *testing.T) {
	mgr := NewManager()
	info, err := mgr.Check(context.Background())
	if err == nil {
		t.Fatalf("expected error outside packaged build, got info=%+v", info)
	}
	if info.HasUpdate {
		t.Fatalf("expected HasUpdate=false, got %+v", info)
	}
	if !strings.Contains(info.ReleaseURL, GitHubRepo) {
		t.Fatalf("unexpected ReleaseURL: %q", info.ReleaseURL)
	}
}

func TestOpenReleasePageRejectsUntrustedURL(t *testing.T) {
	if err := OpenReleasePage("https://evil.example.com/release"); err == nil {
		t.Fatal("expected error for untrusted release URL")
	}
}
