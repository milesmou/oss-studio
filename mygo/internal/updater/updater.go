package updater

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"oss-studio/internal/models"
)

const (
	// GitHubRepo is the repository checked for OSS Studio releases.
	GitHubRepo = "milesmou/OSS-Studio"
	// FallbackVersion is used when running outside a packaged MyGo build.
	FallbackVersion = "1.0.0"
)

// Manager wraps MyGo's native signed updater (mygo.Updater).
type Manager struct {
	mu      sync.Mutex
	pending *mygo.Update
	cancel  context.CancelFunc

	versionFn func() string
}

// NewManager creates an update manager backed by mygo.Updater.
func NewManager() *Manager {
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
		return models.UpdateInfo{}, fmt.Errorf("检查更新失败，请检查网络或代理设置后重试（%v）", err)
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
	if !strings.HasPrefix(target, prefix) {
		return errors.New("无效的 GitHub Release 地址")
	}
	return mygo.Shell.OpenExternal(target)
}
