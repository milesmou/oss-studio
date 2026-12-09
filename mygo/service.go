package main

import (
	"context"
	"encoding/base64"
	"errors"
	"sync"

	"github.com/egoist/mygo"

	"oss-studio/internal/models"
	"oss-studio/internal/oss"
	"oss-studio/internal/storage"
	"oss-studio/internal/updater"
)

// TransferProgressEvent broadcasts transfer progress updates to the frontend.
var TransferProgressEvent = mygo.NewEvent[models.TransferProgress]("transfer-progress")

// UpdateProgressEvent broadcasts auto-update download/install progress to the frontend.
var UpdateProgressEvent = mygo.NewEvent[models.UpdateProgress]("update-progress")

// Studio exposes OSS Studio backend operations to the web frontend via MyGo bindings.
type Studio struct {
	mu        sync.Mutex
	transfers map[string]context.CancelFunc
	store     *storage.WorkspaceStore
	updater   *updater.Manager
}

// NewStudio initializes a Studio service instance.
func NewStudio() *Studio {
	return &Studio{
		transfers: make(map[string]context.CancelFunc),
		store:     storage.NewWorkspaceStore(),
		updater:   updater.NewManager(),
	}
}

func (s *Studio) beginTask(parent context.Context, taskID string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	s.mu.Lock()
	if prev, ok := s.transfers[taskID]; ok {
		prev()
	}
	s.transfers[taskID] = cancel
	s.mu.Unlock()

	cleanup := func() {
		cancel()
		s.mu.Lock()
		delete(s.transfers, taskID)
		s.mu.Unlock()
	}
	return ctx, cleanup
}

// CancelTask cancels an in-flight upload, download, delete, copy or move task.
func (s *Studio) CancelTask(taskID string) {
	s.mu.Lock()
	cancel := s.transfers[taskID]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Studio) clientFor(bucket models.BucketProfile, settings models.OssSettings) (*oss.Client, error) {
	cred, err := storage.RequireCredential(bucket.ID)
	if err != nil {
		return nil, err
	}
	return oss.NewClient(bucket, cred, settings)
}

func emitProgress(taskID string, current, total int, name string, uploadBytes *models.UploadBytes) {
	_ = TransferProgressEvent.Broadcast(models.TransferProgress{
		TaskID:      taskID,
		Current:     current,
		Total:       total,
		Name:        name,
		UploadBytes: uploadBytes,
	})
}

func normalizeCanceledError(err error) error {
	if err == nil {
		return nil
	}
	if err.Error() == oss.Canceled || errors.Is(err, context.Canceled) {
		return errors.New("CANCELED")
	}
	return err
}

// LoadWorkspace loads %LOCALAPPDATA%\OSS-Studio\workspace.json.
func (s *Studio) LoadWorkspace() models.WorkspaceState {
	return s.store.Load()
}

// SaveWorkspace persists workspace state to %LOCALAPPDATA%\OSS-Studio\workspace.json.
func (s *Studio) SaveWorkspace(state models.WorkspaceState) error {
	return s.store.Save(state)
}

// LoadCredential reads the stored AccessKey pair for a bucket from Windows Credential Manager.
func (s *Studio) LoadCredential(bucketID string) (*models.StoredCredential, error) {
	return storage.LoadCredential(bucketID)
}

// SaveCredential stores the AccessKey pair for a bucket in Windows Credential Manager.
func (s *Studio) SaveCredential(bucketID string, credential models.CredentialInput) error {
	return storage.SaveCredential(bucketID, credential)
}

// DeleteCredential removes the AccessKey pair for a bucket from Windows Credential Manager.
func (s *Studio) DeleteCredential(bucketID string) error {
	return storage.DeleteCredential(bucketID)
}

// ListObjects lists objects and child folders under prefix.
func (s *Studio) ListObjects(ctx context.Context, bucket models.BucketProfile, prefix string, settings models.OssSettings) (models.ObjectListResult, error) {
	client, err := s.clientFor(bucket, settings)
	if err != nil {
		return models.ObjectListResult{}, err
	}
	return client.ListObjects(ctx, prefix)
}

// ListChildFolders returns immediate child folder prefixes under prefix.
func (s *Studio) ListChildFolders(ctx context.Context, bucket models.BucketProfile, prefix string, settings models.OssSettings) ([]string, error) {
	client, err := s.clientFor(bucket, settings)
	if err != nil {
		return nil, err
	}
	return client.ListChildFolders(ctx, prefix)
}

// CreateFolder creates a folder marker object.
func (s *Studio) CreateFolder(ctx context.Context, bucket models.BucketProfile, key string, settings models.OssSettings) error {
	client, err := s.clientFor(bucket, settings)
	if err != nil {
		return err
	}
	return client.CreateFolder(ctx, key)
}

// UploadPaths uploads local files and directories under prefix.
func (s *Studio) UploadPaths(
	ctx context.Context,
	taskID string,
	bucket models.BucketProfile,
	prefix string,
	paths []string,
	settings models.OssSettings,
) (models.UploadResult, error) {
	taskCtx, cleanup := s.beginTask(ctx, taskID)
	defer cleanup()

	client, err := s.clientFor(bucket, settings)
	if err != nil {
		return models.UploadResult{}, err
	}
	res, err := client.UploadPaths(taskCtx, paths, prefix, func(current, total int, name string, bytes models.UploadBytes) {
		b := bytes
		emitProgress(taskID, current, total, name, &b)
	})
	return res, normalizeCanceledError(err)
}

// DownloadEntries downloads selected OSS files and folders to destination.
func (s *Studio) DownloadEntries(
	ctx context.Context,
	taskID string,
	bucket models.BucketProfile,
	entries []models.ObjectEntry,
	destination string,
	settings models.OssSettings,
) (models.DownloadResult, error) {
	taskCtx, cleanup := s.beginTask(ctx, taskID)
	defer cleanup()

	client, err := s.clientFor(bucket, settings)
	if err != nil {
		return models.DownloadResult{}, err
	}
	res, err := client.DownloadEntries(taskCtx, entries, destination, func(current, total int, name string) {
		emitProgress(taskID, current, total, name, nil)
	})
	return res, normalizeCanceledError(err)
}

// DeleteEntries recursively deletes selected OSS files and folders.
func (s *Studio) DeleteEntries(
	ctx context.Context,
	taskID string,
	bucket models.BucketProfile,
	entries []models.ObjectEntry,
	settings models.OssSettings,
) (models.DeleteResult, error) {
	taskCtx, cleanup := s.beginTask(ctx, taskID)
	defer cleanup()

	client, err := s.clientFor(bucket, settings)
	if err != nil {
		return models.DeleteResult{}, err
	}
	res, err := client.DeleteEntries(taskCtx, entries, func(current, total int, name string) {
		emitProgress(taskID, current, total, name, nil)
	})
	return res, normalizeCanceledError(err)
}

// CopyEntries copies selected OSS files and folders to targetPrefix within the same bucket.
func (s *Studio) CopyEntries(
	ctx context.Context,
	taskID string,
	bucket models.BucketProfile,
	entries []models.ObjectEntry,
	targetPrefix string,
	settings models.OssSettings,
) (models.CopyResult, error) {
	taskCtx, cleanup := s.beginTask(ctx, taskID)
	defer cleanup()

	client, err := s.clientFor(bucket, settings)
	if err != nil {
		return models.CopyResult{}, err
	}
	res, err := client.CopyEntries(taskCtx, entries, targetPrefix, func(current, total int, name string) {
		emitProgress(taskID, current, total, name, nil)
	})
	return res, normalizeCanceledError(err)
}

// MoveEntries copies selected OSS entries to targetPrefix and deletes the sources.
func (s *Studio) MoveEntries(
	ctx context.Context,
	taskID string,
	bucket models.BucketProfile,
	entries []models.ObjectEntry,
	targetPrefix string,
	settings models.OssSettings,
) (models.CopyResult, error) {
	taskCtx, cleanup := s.beginTask(ctx, taskID)
	defer cleanup()

	client, err := s.clientFor(bucket, settings)
	if err != nil {
		return models.CopyResult{}, err
	}
	res, err := client.CopyEntries(taskCtx, entries, targetPrefix, func(current, total int, name string) {
		emitProgress(taskID, current, total, name, nil)
	})
	if err != nil {
		return models.CopyResult{}, normalizeCanceledError(err)
	}
	if _, err := client.DeleteEntries(taskCtx, entries, func(current, total int, name string) {
		emitProgress(taskID, current, total, name, nil)
	}); err != nil {
		return models.CopyResult{}, normalizeCanceledError(err)
	}
	return res, nil
}

// GetTextObject reads a UTF-8 text object up to maximumBytes.
func (s *Studio) GetTextObject(
	ctx context.Context,
	bucket models.BucketProfile,
	key string,
	maximumBytes int,
	settings models.OssSettings,
) (string, error) {
	client, err := s.clientFor(bucket, settings)
	if err != nil {
		return "", err
	}
	return client.GetText(ctx, key, maximumBytes)
}

// GetObjectBytes reads an object up to maximumBytes and returns base64-encoded data.
func (s *Studio) GetObjectBytes(
	ctx context.Context,
	bucket models.BucketProfile,
	key string,
	maximumBytes int,
	settings models.OssSettings,
) (string, error) {
	client, err := s.clientFor(bucket, settings)
	if err != nil {
		return "", err
	}
	data, err := client.GetBytes(ctx, key, maximumBytes)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(data), nil
}

// PutTextObject saves UTF-8 text content back to OSS.
func (s *Studio) PutTextObject(
	ctx context.Context,
	bucket models.BucketProfile,
	key string,
	content string,
	settings models.OssSettings,
) error {
	client, err := s.clientFor(bucket, settings)
	if err != nil {
		return err
	}
	return client.PutBytes(ctx, key, []byte(content), oss.TextContentType(key))
}

// ObjectAddress returns the direct HTTP(S) URL of an object key.
func (s *Studio) ObjectAddress(bucket models.BucketProfile, key string) (string, error) {
	client, err := oss.NewClient(bucket, models.StoredCredential{}, models.DefaultOssSettings())
	if err != nil {
		return "", err
	}
	return client.Address(key)
}

// PickUploadFiles opens a native multi-file selection dialog.
func (s *Studio) PickUploadFiles(ctx context.Context, title string) ([]string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:    mygo.CallerWindow(ctx),
		Title:     title,
		Multiple:  true,
		Directory: false,
	})
	if errors.Is(err, mygo.ErrCanceled) {
		return nil, nil
	}
	return paths, err
}

// PickUploadFolders opens a native directory selection dialog for uploads.
func (s *Studio) PickUploadFolders(ctx context.Context, title string) ([]string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:    mygo.CallerWindow(ctx),
		Title:     title,
		Multiple:  true,
		Directory: true,
	})
	if errors.Is(err, mygo.ErrCanceled) {
		return nil, nil
	}
	return paths, err
}

// PickDownloadFile opens a native save-file dialog for downloading a single object.
func (s *Studio) PickDownloadFile(ctx context.Context, title, defaultName string) (string, error) {
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		Parent:      mygo.CallerWindow(ctx),
		Title:       title,
		DefaultPath: defaultName,
	})
	if errors.Is(err, mygo.ErrCanceled) {
		return "", nil
	}
	return path, err
}

// PickDownloadDirectory opens a native directory selection dialog for batch downloads.
func (s *Studio) PickDownloadDirectory(ctx context.Context, title string) (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:    mygo.CallerWindow(ctx),
		Title:     title,
		Multiple:  false,
		Directory: true,
	})
	if errors.Is(err, mygo.ErrCanceled) {
		return "", nil
	}
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

// WriteClipboardText copies text to the system clipboard.
func (s *Studio) WriteClipboardText(text string) {
	mygo.Clipboard.WriteText(text)
}

// SetThemeMode updates the native window appearance ("System", "Light", or "Dark").
func (s *Studio) SetThemeMode(mode string) {
	mygo.Theme.SetSource(themeSourceFor(mode))
}

// AppVersion returns the current application semantic version.
func (s *Studio) AppVersion() string {
	return updater.CurrentVersion()
}

// CheckForUpdates checks GitHub Releases (and MyGo Updater when enabled) for a newer version.
func (s *Studio) CheckForUpdates(ctx context.Context) (models.UpdateInfo, error) {
	return s.updater.Check(ctx)
}

// InstallUpdate downloads and installs the pending update, broadcasting UpdateProgressEvent.
func (s *Studio) InstallUpdate(ctx context.Context) error {
	return s.updater.Install(ctx, func(progress models.UpdateProgress) {
		_ = UpdateProgressEvent.Broadcast(progress)
	})
}

// CancelUpdate cancels an in-flight update download.
func (s *Studio) CancelUpdate() {
	s.updater.Cancel()
}

// OpenReleasePage opens the GitHub Release page in the system browser.
func (s *Studio) OpenReleasePage(releaseURL string) error {
	return updater.OpenReleasePage(releaseURL)
}

func themeSourceFor(mode string) mygo.ThemeSource {
	switch mode {
	case "System":
		return mygo.ThemeSystem
	case "Dark":
		return mygo.ThemeDark
	default:
		return mygo.ThemeLight
	}
}
