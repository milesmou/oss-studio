package updater

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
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

func TestCandidateURLsOrder(t *testing.T) {
	src := newMirrorUpdateSource()
	target := "https://github.com/milesmou/oss-studio/releases/latest/download/update-windows-amd64.json"
	got := src.candidateURLs(target)
	want := []string{
		"https://gh-proxy.com/" + target,
		"https://ghproxy.net/" + target,
		target,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("candidateURLs = %v, want %v", got, want)
	}
	if src.routeTimeout != 3*time.Second {
		t.Fatalf("routeTimeout = %v, want 3s", src.routeTimeout)
	}
}

func TestMirrorSourceManifestFallsBackOnTimeoutAndInvalidBody(t *testing.T) {
	var mu sync.Mutex
	var visited []string

	slowMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		visited = append(visited, "mirror1")
		mu.Unlock()
		select {
		case <-r.Context().Done():
		case <-time.After(500 * time.Millisecond):
		}
	}))
	defer slowMirror.Close()

	badMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		visited = append(visited, "mirror2")
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html>bad gateway</html>")
	}))
	defer badMirror.Close()

	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		visited = append(visited, "official")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"version":"1.1.0"}`)
	}))
	defer official.Close()

	src := newMirrorUpdateSourceWith(
		[]string{slowMirror.URL + "/", badMirror.URL + "/", ""},
		80*time.Millisecond,
		official.URL+"/update-windows-amd64.json",
		http.DefaultTransport,
	)

	rc, err := src.Manifest(context.Background(), false)
	if err != nil {
		t.Fatalf("Manifest failed: %v", err)
	}
	defer rc.Close()
	body, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"version":"1.1.0"}` {
		t.Fatalf("unexpected manifest body: %q", string(body))
	}

	mu.Lock()
	gotVisited := slices.Clone(visited)
	mu.Unlock()
	wantVisited := []string{"mirror1", "mirror2", "official"}
	if !slices.Equal(gotVisited, wantVisited) {
		t.Fatalf("visited = %v, want %v", gotVisited, wantVisited)
	}
}

func TestMirrorSourceOpenFallsBackInOrder(t *testing.T) {
	var visited []string

	failMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		visited = append(visited, "mirror1")
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer failMirror.Close()

	okMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		visited = append(visited, "mirror2")
		_, _ = io.WriteString(w, "archive-bytes")
	}))
	defer okMirror.Close()

	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		visited = append(visited, "official")
		_, _ = io.WriteString(w, "official-bytes")
	}))
	defer official.Close()

	src := newMirrorUpdateSourceWith(
		[]string{failMirror.URL + "/", okMirror.URL + "/", ""},
		100*time.Millisecond,
		official.URL+"/update.json",
		http.DefaultTransport,
	)

	rc, err := src.Open(context.Background(), official.URL+"/app.tar.gz")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "archive-bytes" {
		t.Fatalf("got %q, want archive-bytes", string(data))
	}
	if !slices.Equal(visited, []string{"mirror1", "mirror2"}) {
		t.Fatalf("visited = %v, want [mirror1 mirror2]", visited)
	}
}
