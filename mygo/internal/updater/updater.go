package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/netproxy"

	"oss-studio/internal/models"
)

const (
	// GitHubRepo is the repository checked for OSS Studio releases.
	GitHubRepo = "milesmou/oss-studio"
	// FallbackVersion is used when running outside a packaged MyGo build.
	FallbackVersion = "1.0.0"
	// RouteTimeout is the per-route timeout when checking updates or connecting to download.
	RouteTimeout = 3 * time.Second
	// maxManifestBytes mirrors MyGo's 1 MiB manifest limit.
	maxManifestBytes = 1 << 20
)

var defaultRoutePrefixes = []string{
	"https://gh-proxy.com/",
	"https://ghproxy.net/",
	"", // Official GitHub direct route.
}

// mirrorUpdateSource implements mygo.UpdateSource with ordered proxy fallback.
type mirrorUpdateSource struct {
	prefixes     []string
	routeTimeout time.Duration
	manifestURL  string
	manifestHTTP *http.Client
	downloadHTTP *http.Client
}

func newMirrorUpdateSource() *mirrorUpdateSource {
	return newMirrorUpdateSourceWith(
		defaultRoutePrefixes,
		RouteTimeout,
		defaultManifestURL(),
		nil,
	)
}

func defaultManifestURL() string {
	return fmt.Sprintf(
		"https://github.com/%s/releases/latest/download/update-%s-%s.json",
		GitHubRepo,
		runtime.GOOS,
		runtime.GOARCH,
	)
}

func newMirrorUpdateSourceWith(
	prefixes []string,
	routeTimeout time.Duration,
	manifestURL string,
	baseTransport http.RoundTripper,
) *mirrorUpdateSource {
	if baseTransport == nil {
		tr := netproxy.Transport()
		tr.DialContext = (&net.Dialer{
			Timeout:   routeTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext
		tr.TLSHandshakeTimeout = routeTimeout
		tr.ResponseHeaderTimeout = routeTimeout
		baseTransport = tr
	}
	return &mirrorUpdateSource{
		prefixes:     prefixes,
		routeTimeout: routeTimeout,
		manifestURL:  manifestURL,
		manifestHTTP: &http.Client{
			Transport: baseTransport,
			Timeout:   routeTimeout,
		},
		downloadHTTP: &http.Client{
			Transport: baseTransport,
		},
	}
}

func (s *mirrorUpdateSource) candidateURLs(target string) []string {
	urls := make([]string, 0, len(s.prefixes))
	for _, prefix := range s.prefixes {
		if prefix == "" {
			urls = append(urls, target)
		} else {
			urls = append(urls, prefix+target)
		}
	}
	return urls
}

// Manifest fetches the platform update JSON manifest across the configured routes
// in order, enforcing a per-route timeout and validating JSON before accepting.
func (s *mirrorUpdateSource) Manifest(ctx context.Context, _ bool) (io.ReadCloser, error) {
	var lastErr error
	for _, candidate := range s.candidateURLs(s.manifestURL) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		data, err := s.fetchManifestRoute(ctx, candidate)
		if err == nil {
			return io.NopCloser(bytes.NewReader(data)), nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("所有更新线路均不可用")
}

func (s *mirrorUpdateSource) fetchManifestRoute(ctx context.Context, targetURL string) ([]byte, error) {
	routeCtx, cancel := context.WithTimeout(ctx, s.routeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(routeCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "OSS-Studio-Updater/1.0")
	req.Header.Set("Accept", "application/json")

	resp, err := s.manifestHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxManifestBytes {
		return nil, errors.New("更新清单体积超出限制")
	}
	if !json.Valid(data) {
		return nil, errors.New("更新清单格式无效")
	}
	return data, nil
}

// Open streams an update archive or delta file across the configured routes in order.
// Connection and response headers use routeTimeout; body streaming is bounded by ctx.
func (s *mirrorUpdateSource) Open(ctx context.Context, targetURL string) (io.ReadCloser, error) {
	var lastErr error
	for _, candidate := range s.candidateURLs(targetURL) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, candidate, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "OSS-Studio-Updater/1.0")

		resp, err := s.downloadHTTP.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			continue
		}
		return resp.Body, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("所有更新下载线路均不可用")
}

// Manager wraps MyGo's native signed updater (mygo.Updater).
type Manager struct {
	mu      sync.Mutex
	pending *mygo.Update
	cancel  context.CancelFunc

	versionFn func() string
}

// NewManager creates an update manager backed by mygo.Updater with proxy fallback routes.
func NewManager() *Manager {
	mygo.Updater.SetSource(newMirrorUpdateSource())
	return &Manager{
		versionFn: CurrentVersion,
	}
}

// CurrentVersion returns the running app version (falls back to FallbackVersion in dev).
func CurrentVersion() string {
	v := strings.TrimSpace(mygo.App.Version())
	if v == "" || v == "0.0.0" {
		return FallbackVersion
	}
	return strings.TrimPrefix(v, "v")
}

// Check queries mygo.Updater for a signed update on GitHub Releases.
func (m *Manager) Check(ctx context.Context) (models.UpdateInfo, error) {
	current := m.versionFn()
	releasesURL := fmt.Sprintf("https://github.com/%s/releases", GitHubRepo)

	if !mygo.Updater.Enabled() {
		return models.UpdateInfo{
			CurrentVersion: current,
			LatestVersion:  current,
			HasUpdate:      false,
			ReleaseURL:     releasesURL,
		}, errors.New("当前为开发运行或安装目录不可写，暂不支持自动更新")
	}

	up, err := mygo.Updater.Check(ctx)
	if err != nil {
		if errors.Is(err, mygo.ErrUpdatesDisabled) {
			return models.UpdateInfo{
				CurrentVersion: current,
				LatestVersion:  current,
				HasUpdate:      false,
				ReleaseURL:     releasesURL,
			}, errors.New("当前构建未启用自动更新")
		}
		if ctx.Err() != nil {
			return models.UpdateInfo{}, errors.New("CANCELED")
		}
		return models.UpdateInfo{}, errors.New("检查更新失败（已依次尝试加速线路与官方源），请检查网络或代理设置后重试")
	}

	if up == nil {
		m.setPending(nil)
		return models.UpdateInfo{
			CurrentVersion: current,
			LatestVersion:  current,
			HasUpdate:      false,
			ReleaseURL:     releasesURL,
		}, nil
	}

	latest := strings.TrimPrefix(strings.TrimSpace(up.Version), "v")
	published := ""
	if !up.Date.IsZero() {
		published = up.Date.UTC().Format(time.RFC3339)
	}
	info := models.UpdateInfo{
		CurrentVersion: current,
		LatestVersion:  latest,
		HasUpdate:      true,
		ReleaseName:    "OSS Studio v" + latest,
		ReleaseNotes:   strings.TrimSpace(up.Notes),
		ReleaseURL:     fmt.Sprintf("https://github.com/%s/releases/tag/v%s", GitHubRepo, latest),
		PublishedAt:    published,
		InstallKind:    "mygo",
	}
	m.setPending(up)
	return info, nil
}

func (m *Manager) setPending(up *mygo.Update) {
	m.mu.Lock()
	m.pending = up
	m.mu.Unlock()
}

// Cancel aborts an in-flight update download.
func (m *Manager) Cancel() {
	m.mu.Lock()
	cancel := m.cancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Install downloads, verifies signature, applies the pending update (delta or full),
// and relaunches the application.
func (m *Manager) Install(ctx context.Context, onProgress func(models.UpdateProgress)) error {
	m.mu.Lock()
	up := m.pending
	if up == nil {
		m.mu.Unlock()
		return errors.New("当前没有可安装的更新，请先检查更新")
	}
	if m.cancel != nil {
		m.cancel()
	}
	installCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	m.mu.Unlock()

	defer func() {
		cancel()
		m.mu.Lock()
		m.cancel = nil
		m.mu.Unlock()
	}()

	emit := func(stage string, downloaded, total uint64, msg string) {
		if onProgress != nil {
			onProgress(models.UpdateProgress{
				Stage:      stage,
				Downloaded: downloaded,
				Total:      total,
				Message:    msg,
			})
		}
	}

	emit("downloading", 0, 0, "正在下载并校验签名更新…")
	err := up.Install(installCtx, func(downloaded, total int64) {
		if downloaded < 0 {
			downloaded = 0
		}
		if total < 0 {
			total = 0
		}
		emit("downloading", uint64(downloaded), uint64(total), "正在下载更新…")
	})
	if err != nil {
		if installCtx.Err() != nil {
			return errors.New("CANCELED")
		}
		return fmt.Errorf("安装更新失败：%w", err)
	}

	emit("restarting", 1, 1, "更新完成，正在重启应用…")
	go func() {
		time.Sleep(300 * time.Millisecond)
		mygo.App.Relaunch()
	}()
	return nil
}

// OpenReleasePage opens the GitHub release URL in the user's default browser.
func OpenReleasePage(releaseURL string) error {
	target := strings.TrimSpace(releaseURL)
	if target == "" {
		target = fmt.Sprintf("https://github.com/%s/releases", GitHubRepo)
	}
	prefix := fmt.Sprintf("https://github.com/%s/", GitHubRepo)
	if !strings.HasPrefix(strings.ToLower(target), strings.ToLower(prefix)) {
		return errors.New("无效的 GitHub Release 地址")
	}
	return mygo.Shell.OpenExternal(target)
}
