package models

import (
	"slices"
	"strings"
)

// BucketProfile describes a configured OSS bucket connection.
type BucketProfile struct {
	ID             string `json:"Id"`
	Name           string `json:"Name"`
	RegionCode     string `json:"RegionCode"`
	RegionName     string `json:"RegionName"`
	Endpoint       string `json:"Endpoint"`
	UseHttps       bool   `json:"UseHttps"`
	Prefix         string `json:"Prefix"`
	RequestPayer   bool   `json:"RequestPayer"`
	Note           string `json:"Note"`
	KeepLogin      bool   `json:"KeepLogin"`
	RememberSecret bool   `json:"RememberSecret"`
	EndpointMode   string `json:"EndpointMode"`
	DisplayName    string `json:"DisplayName"`
}

// DefaultBucketProfile returns a BucketProfile populated with defaults.
func DefaultBucketProfile() BucketProfile {
	return BucketProfile{
		UseHttps:       true,
		KeepLogin:      true,
		RememberSecret: true,
		EndpointMode:   "Default",
	}
}

// NormalizePrefix normalizes an OSS directory prefix so empty means bucket root
// and non-empty prefixes end with "/".
func NormalizePrefix(value string) string {
	trimmed := strings.Trim(strings.TrimSpace(value), "/")
	if trimmed == "" {
		return ""
	}
	return trimmed + "/"
}

// DirectoryBookmark stores a saved bucket directory shortcut.
type DirectoryBookmark struct {
	ID          string `json:"Id"`
	BucketID    string `json:"BucketId"`
	Prefix      string `json:"Prefix"`
	DisplayName string `json:"DisplayName"`
}

// WorkspaceState persists buckets, open tabs, bookmarks and user settings.
type WorkspaceState struct {
	Buckets               []BucketProfile     `json:"Buckets"`
	OpenBucketIds         []string            `json:"OpenBucketIds"`
	ActiveBucketID        string              `json:"ActiveBucketId"`
	Bookmarks             []DirectoryBookmark `json:"Bookmarks"`
	UploadConcurrency     uint32              `json:"UploadConcurrency"`
	DownloadConcurrency   uint32              `json:"DownloadConcurrency"`
	RequestTimeoutSeconds uint32              `json:"RequestTimeoutSeconds"`
	RetryCount            uint32              `json:"RetryCount"`
	ThemeMode             string              `json:"ThemeMode"`
}

// DefaultWorkspaceState returns the default workspace configuration.
func DefaultWorkspaceState() WorkspaceState {
	return WorkspaceState{
		Buckets:               []BucketProfile{},
		OpenBucketIds:         []string{},
		ActiveBucketID:        "",
		Bookmarks:             []DirectoryBookmark{},
		UploadConcurrency:     3,
		DownloadConcurrency:   3,
		RequestTimeoutSeconds: 60,
		RetryCount:            5,
		ThemeMode:             "Light",
	}
}

var sampleBucketIDs = []string{
	"bucket-prod-images",
	"bucket-web-static",
	"bucket-app-backups",
	"bucket-audit-archive",
	"bucket-test-assets",
	"bucket-test-logs",
}

// Normalize sanitizes workspace fields, removes legacy sample buckets, clamps
// concurrency/timeout/retry settings, and keeps tabs/bookmarks consistent.
func (w *WorkspaceState) Normalize() {
	buckets := make([]BucketProfile, 0, len(w.Buckets))
	for _, b := range w.Buckets {
		if slices.Contains(sampleBucketIDs, b.ID) {
			continue
		}
		b.Prefix = NormalizePrefix(b.Prefix)
		switch b.EndpointMode {
		case "Default", "Custom", "Cname":
		default:
			b.EndpointMode = "Default"
		}
		buckets = append(buckets, b)
	}
	w.Buckets = buckets

	w.UploadConcurrency = clampUint32(w.UploadConcurrency, 1, 8)
	w.DownloadConcurrency = clampUint32(w.DownloadConcurrency, 1, 8)
	w.RequestTimeoutSeconds = clampUint32(w.RequestTimeoutSeconds, 10, 300)
	if w.RetryCount > 5 {
		w.RetryCount = 5
	}
	switch w.ThemeMode {
	case "System", "Light", "Dark":
	default:
		w.ThemeMode = "Light"
	}

	bucketIDSet := make(map[string]struct{}, len(w.Buckets))
	for _, b := range w.Buckets {
		bucketIDSet[b.ID] = struct{}{}
	}

	openIDs := make([]string, 0, len(w.OpenBucketIds))
	for _, id := range w.OpenBucketIds {
		if _, ok := bucketIDSet[id]; ok {
			openIDs = append(openIDs, id)
		}
	}
	w.OpenBucketIds = openIDs

	type bookmarkKey struct {
		bucketID string
		prefix   string
	}
	seenBookmarks := make(map[bookmarkKey]struct{}, len(w.Bookmarks))
	bookmarks := make([]DirectoryBookmark, 0, len(w.Bookmarks))
	for _, bm := range w.Bookmarks {
		if _, ok := bucketIDSet[bm.BucketID]; !ok {
			continue
		}
		bm.Prefix = NormalizePrefix(bm.Prefix)
		key := bookmarkKey{bucketID: bm.BucketID, prefix: bm.Prefix}
		if _, dup := seenBookmarks[key]; dup {
			continue
		}
		seenBookmarks[key] = struct{}{}
		bookmarks = append(bookmarks, bm)
	}
	w.Bookmarks = bookmarks

	if len(w.OpenBucketIds) == 0 && len(w.Buckets) > 0 {
		w.OpenBucketIds = append(w.OpenBucketIds, w.Buckets[0].ID)
	}
	if !slices.Contains(w.OpenBucketIds, w.ActiveBucketID) {
		if len(w.OpenBucketIds) > 0 {
			w.ActiveBucketID = w.OpenBucketIds[0]
		} else {
			w.ActiveBucketID = ""
		}
	}
}

func clampUint32(value, minVal, maxVal uint32) uint32 {
	if value < minVal {
		return minVal
	}
	if value > maxVal {
		return maxVal
	}
	return value
}

// ObjectEntry represents an object or folder in an OSS listing.
type ObjectEntry struct {
	Name         string  `json:"Name"`
	IsFolder     bool    `json:"IsFolder"`
	Size         string  `json:"Size"`
	StorageClass string  `json:"StorageClass"`
	LastModified *string `json:"LastModified"`
	Key          string  `json:"Key"`
	SizeBytes    uint64  `json:"SizeBytes"`
}

// OssSettings holds transfer and network parameters for OSS requests.
type OssSettings struct {
	UploadConcurrency     int    `json:"uploadConcurrency"`
	DownloadConcurrency   int    `json:"downloadConcurrency"`
	RequestTimeoutSeconds uint64 `json:"requestTimeoutSeconds"`
	RetryCount            uint32 `json:"retryCount"`
}

// DefaultOssSettings returns the default OSS request settings.
func DefaultOssSettings() OssSettings {
	return OssSettings{
		UploadConcurrency:     3,
		DownloadConcurrency:   3,
		RequestTimeoutSeconds: 60,
		RetryCount:            5,
	}
}

// Normalized returns a copy of OssSettings clamped to valid bounds.
func (s OssSettings) Normalized() OssSettings {
	out := s
	if out.UploadConcurrency < 1 {
		out.UploadConcurrency = 1
	} else if out.UploadConcurrency > 8 {
		out.UploadConcurrency = 8
	}
	if out.DownloadConcurrency < 1 {
		out.DownloadConcurrency = 1
	} else if out.DownloadConcurrency > 8 {
		out.DownloadConcurrency = 8
	}
	if out.RequestTimeoutSeconds < 10 {
		out.RequestTimeoutSeconds = 10
	} else if out.RequestTimeoutSeconds > 300 {
		out.RequestTimeoutSeconds = 300
	}
	if out.RetryCount > 5 {
		out.RetryCount = 5
	}
	return out
}

// ObjectListResult is returned when listing objects in a prefix.
type ObjectListResult struct {
	Objects           []ObjectEntry `json:"objects"`
	Endpoint          string        `json:"endpoint"`
	RegionCode        string        `json:"regionCode"`
	EndpointCorrected bool          `json:"endpointCorrected"`
}

// UploadBytes tracks sent and total bytes for an upload task.
type UploadBytes struct {
	Sent  uint64 `json:"sent"`
	Total uint64 `json:"total"`
}

// TransferProgress is emitted to the frontend during transfer/batch tasks.
type TransferProgress struct {
	TaskID      string       `json:"taskId"`
	Current     int          `json:"current"`
	Total       int          `json:"total"`
	Name        string       `json:"name"`
	UploadBytes *UploadBytes `json:"uploadBytes,omitempty"`
}

// DownloadResult summarizes a download task.
type DownloadResult struct {
	FileCount    int `json:"fileCount"`
	RenamedCount int `json:"renamedCount"`
}

// UploadResult summarizes an upload task.
type UploadResult struct {
	FileCount int `json:"fileCount"`
}

// CopyResult summarizes a copy or move task.
type CopyResult struct {
	ObjectCount int `json:"objectCount"`
}

// DeleteResult summarizes a delete task.
type DeleteResult struct {
	ObjectCount int `json:"objectCount"`
}

// CredentialInput carries AccessKey credentials to store in Windows Credential Manager.
type CredentialInput struct {
	AccessKeyID     string `json:"accessKeyId"`
	AccessKeySecret string `json:"accessKeySecret"`
}

// StoredCredential represents credentials read from Windows Credential Manager.
type StoredCredential struct {
	AccessKeyID     string `json:"accessKeyId"`
	AccessKeySecret string `json:"accessKeySecret"`
}

// UpdateInfo describes the result of checking GitHub Releases / MyGo Updater.
type UpdateInfo struct {
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion"`
	HasUpdate      bool   `json:"hasUpdate"`
	ReleaseName    string `json:"releaseName"`
	ReleaseNotes   string `json:"releaseNotes"`
	ReleaseURL     string `json:"releaseUrl"`
	PublishedAt    string `json:"publishedAt"`
	AssetName      string `json:"assetName"`
	AssetSize      uint64 `json:"assetSize"`
	InstallKind    string `json:"installKind"` // "mygo", "replace", "installer", "manual"
}

// UpdateProgress reports download/install progress for an active update.
type UpdateProgress struct {
	Stage      string `json:"stage"` // "downloading", "installing", "restarting"
	Downloaded uint64 `json:"downloaded"`
	Total      uint64 `json:"total"`
	Message    string `json:"message"`
}
