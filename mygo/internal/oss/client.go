package oss

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/netproxy"

	"oss-studio/internal/models"
)

const (
	maxKeys          = 999
	maxDeleteBatch   = 1000
	Canceled         = "CANCELED"
	signatureVersion = "OSS4-HMAC-SHA256"
	unsignedPayload  = "UNSIGNED-PAYLOAD"
)

// Failure represents a structured OSS or network error.
type Failure struct {
	Status   int
	Code     string
	Message  string
	Endpoint string
}

func (f *Failure) Error() string {
	if f.Status > 0 && f.Code != "" {
		return fmt.Sprintf("%d %s: %s", f.Status, f.Code, f.Message)
	}
	if f.Code == "" {
		return f.Message
	}
	return fmt.Sprintf("%s: %s", f.Code, f.Message)
}

// Client talks to Aliyun OSS using V4 signatures and system proxy settings.
type Client struct {
	bucket     models.BucketProfile
	credential models.StoredCredential
	settings   models.OssSettings
	httpClient *http.Client
}

type queryParam struct {
	name  string
	value string
}

type requestBody struct {
	kind    int // 0=empty, 1=bytes, 2=file
	data    []byte
	path    string
	size    int64
	onBytes func(uint64)
}

func (b requestBody) contentLength() int64 {
	switch b.kind {
	case 1:
		return int64(len(b.data))
	case 2:
		return b.size
	default:
		return 0
	}
}

// NewClient creates a new OSS client configured with Windows/system proxy support.
func NewClient(
	bucket models.BucketProfile,
	credential models.StoredCredential,
	settings models.OssSettings,
) (*Client, error) {
	if strings.TrimSpace(bucket.Name) == "" {
		return nil, errors.New("Bucket 名称不能为空")
	}
	if strings.TrimSpace(bucket.Endpoint) == "" {
		return nil, errors.New("资源桶 Endpoint 不能为空")
	}
	normalized := settings.Normalized()
	timeout := time.Duration(normalized.RequestTimeoutSeconds) * time.Second
	transport := netproxy.Transport()
	transport.DialContext = (&net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	}).DialContext
	transport.TLSHandshakeTimeout = timeout

	return &Client{
		bucket:     bucket,
		credential: credential,
		settings:   normalized,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   timeout,
		},
	}, nil
}

func (c *Client) cloneWithEndpoint(endpoint, regionCode string) *Client {
	cp := *c
	cp.bucket.Endpoint = endpoint
	cp.bucket.RegionCode = regionCode
	return &cp
}

// Address builds the direct HTTP(S) URL for an object key.
func (c *Client) Address(key string) (string, error) {
	endpoint := normalizeEndpoint(c.bucket.Endpoint)
	if endpoint == "" {
		return "", errors.New("资源桶 Endpoint 不能为空")
	}
	host := c.hostFor(endpoint)
	scheme := "http"
	if c.bucket.UseHttps {
		scheme = "https"
	}
	encoded := uriEncode(strings.TrimLeft(key, "/"), false)
	return fmt.Sprintf("%s://%s/%s", scheme, host, encoded), nil
}

func (c *Client) hostFor(endpoint string) string {
	ep := normalizeEndpoint(endpoint)
	if strings.EqualFold(c.bucket.EndpointMode, "Cname") {
		return ep
	}
	return c.bucket.Name + "." + ep
}

// ListObjects lists objects and immediate child folders under prefix, with
// automatic endpoint redirection when OSS indicates a different region endpoint.
func (c *Client) ListObjects(ctx context.Context, prefix string) (models.ObjectListResult, error) {
	requestedPrefix := models.NormalizePrefix(prefix)
	result, failure, objects := c.listObjectsWithEndpoint(ctx, c.bucket.Endpoint, requestedPrefix)
	if failure == nil {
		result.Endpoint = c.bucket.Endpoint
		result.RegionCode = c.bucket.RegionCode
		return result, nil
	}
	endpoint, regionCode, ok := redirectRegion(failure.Endpoint, c.bucket.Endpoint)
	if !ok {
		return models.ObjectListResult{}, failure
	}
	corrected := c.cloneWithEndpoint(endpoint, regionCode)
	result2, failure2, _ := corrected.listObjectsWithEndpoint(ctx, endpoint, requestedPrefix)
	if failure2 != nil {
		if len(objects) == 0 {
			return models.ObjectListResult{}, failure2
		}
		return models.ObjectListResult{}, fmt.Errorf("%s（已尝试自动修正 Endpoint）", failure2.Error())
	}
	result2.Endpoint = endpoint
	result2.RegionCode = regionCode
	result2.EndpointCorrected = true
	return result2, nil
}

func (c *Client) listObjectsWithEndpoint(
	ctx context.Context,
	endpoint string,
	prefix string,
) (models.ObjectListResult, *Failure, []models.ObjectEntry) {
	host := c.hostFor(endpoint)
	entries := make([]models.ObjectEntry, 0)
	var continuationToken string

	for {
		query := []queryParam{
			{name: "delimiter", value: "/"},
			{name: "list-type", value: "2"},
			{name: "max-keys", value: strconv.Itoa(maxKeys)},
			{name: "prefix", value: prefix},
		}
		if continuationToken != "" {
			query = append(query, queryParam{name: "continuation-token", value: continuationToken})
		}
		resp, fail := c.send(ctx, http.MethodGet, endpoint, "", query, requestBody{}, "")
		if fail != nil {
			return models.ObjectListResult{}, fail, nil
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return models.ObjectListResult{}, networkFailure(readErr, host), nil
		}
		var page listBucketResultXML
		if err := xml.Unmarshal(body, &page); err != nil {
			return models.ObjectListResult{}, parseFailureDetail(err), nil
		}

		for _, common := range page.CommonPrefixes {
			key := common.Prefix
			name := strings.TrimRight(relativeName(key, prefix), "/")
			if name != "" {
				entries = append(entries, models.ObjectEntry{
					Name:         name,
					IsFolder:     true,
					Size:         "—",
					StorageClass: "—",
					LastModified: nil,
					Key:          key,
					SizeBytes:    0,
				})
			}
		}

		for _, item := range page.Contents {
			if item.Key == "" || item.Key == prefix {
				continue
			}
			name := relativeName(item.Key, prefix)
			if name == "" {
				continue
			}
			storageClass := item.StorageClass
			if storageClass == "" {
				storageClass = "Standard"
			}
			var lastMod *string
			if item.LastModified != "" {
				if parsed, err := time.Parse(time.RFC3339Nano, item.LastModified); err == nil {
					formatted := parsed.UTC().Format(time.RFC3339Nano)
					lastMod = &formatted
				}
			}
			entries = append(entries, models.ObjectEntry{
				Name:         name,
				IsFolder:     false,
				Size:         formatSize(item.Size),
				StorageClass: storageClass,
				LastModified: lastMod,
				Key:          item.Key,
				SizeBytes:    item.Size,
			})
		}

		if page.IsTruncated && page.NextContinuationToken != "" {
			continuationToken = page.NextContinuationToken
		} else {
			break
		}
	}

	seen := make(map[string]struct{}, len(entries))
	deduped := entries[:0]
	for _, entry := range entries {
		if _, exists := seen[entry.Key]; !exists {
			seen[entry.Key] = struct{}{}
			deduped = append(deduped, entry)
		}
	}
	sort.Slice(deduped, func(i, j int) bool {
		if deduped[i].IsFolder != deduped[j].IsFolder {
			return deduped[i].IsFolder
		}
		return strings.ToLower(deduped[i].Name) < strings.ToLower(deduped[j].Name)
	})

	return models.ObjectListResult{
		Objects: deduped,
	}, nil, nil
}

// ListChildFolders returns immediate sub-folder prefixes under prefix.
func (c *Client) ListChildFolders(ctx context.Context, prefix string) ([]string, error) {
	prefix = models.NormalizePrefix(prefix)
	var continuationToken string
	folders := make(map[string]struct{})
	for {
		query := []queryParam{
			{name: "delimiter", value: "/"},
			{name: "list-type", value: "2"},
			{name: "max-keys", value: strconv.Itoa(maxKeys)},
			{name: "prefix", value: prefix},
		}
		if continuationToken != "" {
			query = append(query, queryParam{name: "continuation-token", value: continuationToken})
		}
		resp, fail := c.send(ctx, http.MethodGet, c.bucket.Endpoint, "", query, requestBody{}, "")
		if fail != nil {
			return nil, fail
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var page listBucketResultXML
		if err := xml.Unmarshal(body, &page); err != nil {
			return nil, err
		}
		for _, common := range page.CommonPrefixes {
			folders[common.Prefix] = struct{}{}
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			break
		}
		continuationToken = page.NextContinuationToken
	}

	result := make([]string, 0, len(folders))
	for f := range folders {
		result = append(result, f)
	}
	sort.Slice(result, func(i, j int) bool {
		return strings.ToLower(result[i]) < strings.ToLower(result[j])
	})
	return result, nil
}

// ListAllKeys lists all non-folder object keys recursively under prefix.
func (c *Client) ListAllKeys(ctx context.Context, prefix string) ([]models.ObjectEntry, error) {
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	var continuationToken string
	entries := make([]models.ObjectEntry, 0)
	for {
		query := []queryParam{
			{name: "list-type", value: "2"},
			{name: "max-keys", value: strconv.Itoa(maxKeys)},
			{name: "prefix", value: prefix},
		}
		if continuationToken != "" {
			query = append(query, queryParam{name: "continuation-token", value: continuationToken})
		}
		resp, fail := c.send(ctx, http.MethodGet, c.bucket.Endpoint, "", query, requestBody{}, "")
		if fail != nil {
			return nil, fail
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var page listBucketResultXML
		if err := xml.Unmarshal(body, &page); err != nil {
			return nil, err
		}
		for _, item := range page.Contents {
			if item.Key == "" || strings.HasSuffix(item.Key, "/") {
				continue
			}
			entries = append(entries, models.ObjectEntry{
				Name:         relativeName(item.Key, prefix),
				IsFolder:     false,
				Size:         formatSize(item.Size),
				StorageClass: item.StorageClass,
				LastModified: nil,
				Key:          item.Key,
				SizeBytes:    item.Size,
			})
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			break
		}
		continuationToken = page.NextContinuationToken
	}
	return entries, nil
}

func (c *Client) listKeyPageForDelete(
	ctx context.Context,
	prefix string,
	continuationToken string,
) ([]string, string, error) {
	query := []queryParam{
		{name: "list-type", value: "2"},
		{name: "max-keys", value: strconv.Itoa(maxKeys)},
		{name: "prefix", value: prefix},
	}
	if continuationToken != "" {
		query = append(query, queryParam{name: "continuation-token", value: continuationToken})
	}
	resp, fail := c.send(ctx, http.MethodGet, c.bucket.Endpoint, "", query, requestBody{}, "")
	if fail != nil {
		return nil, "", fail
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, "", err
	}
	var page listBucketResultXML
	if err := xml.Unmarshal(body, &page); err != nil {
		return nil, "", err
	}
	keys := make([]string, 0, len(page.Contents))
	for _, item := range page.Contents {
		if item.Key != "" {
			keys = append(keys, item.Key)
		}
	}
	next := ""
	if page.IsTruncated {
		next = page.NextContinuationToken
	}
	return keys, next, nil
}

// CreateFolder creates a zero-byte folder marker object ending with "/".
func (c *Client) CreateFolder(ctx context.Context, key string) error {
	folderKey := key
	if !strings.HasSuffix(folderKey, "/") {
		folderKey += "/"
	}
	resp, fail := c.send(
		ctx,
		http.MethodPut,
		c.bucket.Endpoint,
		folderKey,
		nil,
		requestBody{kind: 1, data: []byte{}},
		"application/octet-stream",
	)
	if fail != nil {
		return fail
	}
	resp.Body.Close()
	return nil
}

// PutBytes uploads raw bytes to key with the specified contentType.
func (c *Client) PutBytes(ctx context.Context, key string, data []byte, contentType string) error {
	resp, fail := c.send(
		ctx,
		http.MethodPut,
		c.bucket.Endpoint,
		key,
		nil,
		requestBody{kind: 1, data: data},
		contentType,
	)
	if fail != nil {
		return fail
	}
	resp.Body.Close()
	return nil
}

func (c *Client) putFile(
	ctx context.Context,
	key string,
	localPath string,
	size int64,
	onBytes func(uint64),
) error {
	contentType := contentTypeForPath(localPath)
	resp, fail := c.send(
		ctx,
		http.MethodPut,
		c.bucket.Endpoint,
		key,
		nil,
		requestBody{
			kind:    2,
			path:    localPath,
			size:    size,
			onBytes: onBytes,
		},
		contentType,
	)
	if fail != nil {
		return fail
	}
	resp.Body.Close()
	return nil
}

// GetBytes downloads an object into memory up to maximumBytes.
func (c *Client) GetBytes(ctx context.Context, key string, maximumBytes int) ([]byte, error) {
	resp, fail := c.send(ctx, http.MethodGet, c.bucket.Endpoint, key, nil, requestBody{}, "")
	if fail != nil {
		return nil, fail
	}
	defer resp.Body.Close()
	if resp.ContentLength > 0 && resp.ContentLength > int64(maximumBytes) {
		return nil, fmt.Errorf("文件不能超过 %d MB", maximumBytes/1024/1024)
	}
	limited := io.LimitReader(resp.Body, int64(maximumBytes)+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New(Canceled)
		}
		return nil, err
	}
	if len(data) > maximumBytes {
		return nil, fmt.Errorf("文件不能超过 %d MB", maximumBytes/1024/1024)
	}
	return data, nil
}

// GetText downloads and validates a UTF-8 text object, stripping a leading UTF-8 BOM.
func (c *Client) GetText(ctx context.Context, key string, maximumBytes int) (string, error) {
	data, err := c.GetBytes(ctx, key, maximumBytes)
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", errors.New("文件内容包含二进制数据，无法使用文本编辑器打开")
	}
	if !utf8.Valid(data) {
		return "", errors.New("文件不是有效的 UTF-8 文本，暂不支持在线编辑")
	}
	text := string(data)
	return strings.TrimPrefix(text, "\ufeff"), nil
}

// DownloadKey streams an object to a local file via a temporary .oss-studio-part file.
func (c *Client) DownloadKey(ctx context.Context, key string, localPath string) error {
	if parent := filepath.Dir(localPath); parent != "" && parent != "." {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return err
		}
	}
	temporary := localPath + ".oss-studio-part"
	resp, fail := c.send(ctx, http.MethodGet, c.bucket.Endpoint, key, nil, requestBody{}, "")
	if fail != nil {
		return fail
	}
	defer resp.Body.Close()

	file, err := os.Create(temporary)
	if err != nil {
		return err
	}
	buf := make([]byte, 64*1024)
	var writeErr error
	for {
		if ctx.Err() != nil {
			writeErr = errors.New(Canceled)
			break
		}
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := file.Write(buf[:n]); wErr != nil {
				writeErr = wErr
				break
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			if ctx.Err() != nil {
				writeErr = errors.New(Canceled)
			} else {
				writeErr = rErr
			}
			break
		}
	}
	if writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		_ = os.Remove(temporary)
		return writeErr
	}
	if _, err := os.Stat(localPath); err == nil {
		if err := os.Remove(localPath); err != nil {
			_ = os.Remove(temporary)
			return err
		}
	}
	if err := os.Rename(temporary, localPath); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

// DeleteKey deletes a single object.
func (c *Client) DeleteKey(ctx context.Context, key string) error {
	resp, fail := c.send(ctx, http.MethodDelete, c.bucket.Endpoint, key, nil, requestBody{}, "")
	if fail != nil {
		return fail
	}
	resp.Body.Close()
	return nil
}

// DeleteKeysBatch deletes up to 1000 keys in one OSS multi-object delete request.
func (c *Client) DeleteKeysBatch(ctx context.Context, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	if len(keys) == 1 {
		return c.DeleteKey(ctx, keys[0])
	}
	body := buildDeleteBatchXML(keys)
	sum := md5.Sum(body)
	headers := http.Header{}
	headers.Set("Content-Md5", base64.StdEncoding.EncodeToString(sum[:]))
	query := []queryParam{{name: "delete", value: ""}}
	resp, fail := c.sendWithHeaders(
		ctx,
		http.MethodPost,
		c.bucket.Endpoint,
		"",
		query,
		requestBody{kind: 1, data: body},
		"application/xml",
		headers,
	)
	if fail != nil {
		return fail
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	trimmed := strings.TrimSpace(string(raw))
	if trimmed != "" {
		var parsed batchDeleteResultXML
		if err := xml.Unmarshal([]byte(trimmed), &parsed); err == nil && len(parsed.Errors) > 0 {
			first := parsed.Errors[0]
			code := first.Code
			if code == "" {
				code = "DELETE_FAILED"
			}
			msg := first.Message
			if msg == "" {
				msg = "部分对象删除失败"
			}
			return fmt.Errorf("批量删除失败（%d 个对象未删除，%s：%s）", len(parsed.Errors), code, msg)
		}
	}
	return nil
}

// CopyKey copies a single object within the same bucket without overwriting.
func (c *Client) CopyKey(ctx context.Context, sourceKey, targetKey string) error {
	source := fmt.Sprintf("/%s/%s", c.bucket.Name, uriEncode(sourceKey, true))
	headers := http.Header{}
	headers.Set("x-oss-copy-source", source)
	headers.Set("x-oss-forbid-overwrite", "true")
	resp, fail := c.sendWithHeaders(
		ctx,
		http.MethodPut,
		c.bucket.Endpoint,
		targetKey,
		nil,
		requestBody{},
		"",
		headers,
	)
	if fail != nil {
		return fail
	}
	resp.Body.Close()
	return nil
}

type uploadItem struct {
	path string
	key  string
	size int64
	err  error
}

// UploadPaths uploads files and directories recursively under prefix with streaming byte progress.
func (c *Client) UploadPaths(
	ctx context.Context,
	paths []string,
	prefix string,
	onProgress func(current, total int, name string, bytes models.UploadBytes),
) (models.UploadResult, error) {
	if ctx.Err() != nil {
		return models.UploadResult{}, errors.New(Canceled)
	}
	collected := collectUploads(prefix, paths)
	items := make([]uploadItem, len(collected))
	var totalBytes uint64
	for i, pair := range collected {
		info, err := os.Stat(pair.path)
		if err != nil {
			items[i] = uploadItem{
				path: pair.path,
				key:  pair.key,
				err:  fmt.Errorf("读取文件失败 %s：%w", pair.path, err),
			}
			continue
		}
		size := info.Size()
		items[i] = uploadItem{path: pair.path, key: pair.key, size: size}
		totalBytes += uint64(size)
	}
	if ctx.Err() != nil {
		return models.UploadResult{}, errors.New(Canceled)
	}

	total := len(items)
	var mu sync.Mutex
	fileBytes := make([]uint64, total)
	bytesState := models.UploadBytes{Sent: 0, Total: totalBytes}
	completed := 0
	lastUpdate := time.Now()

	if onProgress != nil {
		onProgress(0, total, "正在上传…", bytesState)
	}

	report := func(index int, key string, sent uint64, finished bool) {
		mu.Lock()
		previous := fileBytes[index]
		fileBytes[index] = sent
		bytesState.Sent = bytesState.Sent - previous + sent
		if finished {
			completed++
		}
		shouldEmit := finished ||
			sent < previous ||
			(sent > previous && bytesState.Sent == bytesState.Total) ||
			time.Since(lastUpdate) >= 150*time.Millisecond
		var snapCompleted int
		var snapBytes models.UploadBytes
		if shouldEmit {
			lastUpdate = time.Now()
			snapCompleted = completed
			snapBytes = bytesState
		}
		mu.Unlock()
		if shouldEmit && onProgress != nil {
			onProgress(snapCompleted, total, key, snapBytes)
		}
	}

	limit := c.settings.UploadConcurrency
	if limit < 1 {
		limit = 1
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex

	setErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}

	for i, item := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, it uploadItem) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				setErr(errors.New(Canceled))
				return
			}
			if it.err != nil {
				setErr(it.err)
				return
			}
			err := c.putFile(ctx, it.key, it.path, it.size, func(sent uint64) {
				report(idx, it.key, sent, false)
			})
			if err != nil {
				setErr(err)
				return
			}
			report(idx, it.key, uint64(it.size), true)
		}(i, item)
	}
	wg.Wait()

	if firstErr != nil {
		return models.UploadResult{}, firstErr
	}
	return models.UploadResult{FileCount: total}, nil
}

// DownloadEntries downloads files and folders to destination with conflict renaming.
func (c *Client) DownloadEntries(
	ctx context.Context,
	entries []models.ObjectEntry,
	destination string,
	onProgress func(current, total int, name string),
) (models.DownloadResult, error) {
	singleFile := len(entries) == 1 && !entries[0].IsFolder
	if singleFile {
		if parent := filepath.Dir(destination); parent != "" && parent != "." {
			if err := os.MkdirAll(parent, 0o755); err != nil {
				return models.DownloadResult{}, err
			}
		}
	} else {
		if err := os.MkdirAll(destination, 0o755); err != nil {
			return models.DownloadResult{}, err
		}
	}

	var reservedMu sync.Mutex
	reserved := make(map[string]struct{})
	limit := c.settings.DownloadConcurrency
	if limit < 1 {
		limit = 1
	}
	total := len(entries)
	var completed atomic.Int64
	var fileCount atomic.Int64
	var renamed atomic.Int64

	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex

	setErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}

	for _, entry := range entries {
		wg.Add(1)
		sem <- struct{}{}
		go func(e models.ObjectEntry) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				setErr(errors.New(Canceled))
				return
			}
			if e.IsFolder {
				res, err := c.downloadFolder(ctx, e.Key, destination)
				if err != nil {
					setErr(err)
					return
				}
				fileCount.Add(int64(res.FileCount))
				renamed.Add(int64(res.RenamedCount))
			} else {
				requested := destination
				if !singleFile {
					requested = filepath.Join(destination, sanitizeSegment(e.Name))
				}
				reservedMu.Lock()
				target := uniqueDownloadPath(requested, reserved)
				reservedMu.Unlock()
				if target != requested {
					renamed.Add(1)
				}
				if err := c.DownloadKey(ctx, e.Key, target); err != nil {
					setErr(err)
					return
				}
				fileCount.Add(1)
			}
			cur := int(completed.Add(1))
			if onProgress != nil {
				onProgress(cur, total, e.Name)
			}
		}(entry)
	}
	wg.Wait()

	if firstErr != nil {
		return models.DownloadResult{}, firstErr
	}
	return models.DownloadResult{
		FileCount:    int(fileCount.Load()),
		RenamedCount: int(renamed.Load()),
	}, nil
}

func (c *Client) downloadFolder(ctx context.Context, prefix string, destination string) (models.DownloadResult, error) {
	objects, err := c.ListAllKeys(ctx, prefix)
	if err != nil {
		return models.DownloadResult{}, err
	}
	trimmed := strings.TrimRight(prefix, "/")
	folderName := path.Base(trimmed)
	if folderName == "" || folderName == "." || folderName == "/" {
		folderName = c.bucket.Name
	}
	targetRoot := filepath.Join(destination, sanitizeSegment(folderName))
	if err := os.MkdirAll(targetRoot, 0o755); err != nil {
		return models.DownloadResult{}, err
	}

	reserved := make(map[string]struct{})
	type dlTask struct {
		key  string
		path string
	}
	tasks := make([]dlTask, 0, len(objects))
	renamed := 0
	for _, entry := range objects {
		rel := strings.TrimLeft(strings.TrimPrefix(entry.Key, prefix), "/")
		rawSegs := strings.Split(rel, "/")
		segs := make([]string, 0, len(rawSegs))
		for _, seg := range rawSegs {
			if seg != "" {
				segs = append(segs, sanitizeSegment(seg))
			}
		}
		if len(segs) == 0 {
			continue
		}
		requested := filepath.Join(append([]string{targetRoot}, segs...)...)
		target := uniqueDownloadPath(requested, reserved)
		if target != requested {
			renamed++
		}
		tasks = append(tasks, dlTask{key: entry.Key, path: target})
	}

	limit := c.settings.DownloadConcurrency
	if limit < 1 {
		limit = 1
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex
	var count atomic.Int64

	for _, t := range tasks {
		wg.Add(1)
		sem <- struct{}{}
		go func(task dlTask) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := c.DownloadKey(ctx, task.key, task.path); err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
				return
			}
			count.Add(1)
		}(t)
	}
	wg.Wait()
	if firstErr != nil {
		return models.DownloadResult{}, firstErr
	}
	return models.DownloadResult{
		FileCount:    int(count.Load()),
		RenamedCount: renamed,
	}, nil
}

// CopyEntries copies files and folders to targetPrefix within the same bucket.
func (c *Client) CopyEntries(
	ctx context.Context,
	entries []models.ObjectEntry,
	targetPrefix string,
	onProgress func(current, total int, name string),
) (models.CopyResult, error) {
	destination := models.NormalizePrefix(targetPrefix)
	type copyPair struct {
		source string
		target string
	}
	copies := make([]copyPair, 0, len(entries))
	for _, entry := range entries {
		if ctx.Err() != nil {
			return models.CopyResult{}, errors.New(Canceled)
		}
		if entry.IsFolder {
			items, err := c.ListAllKeys(ctx, entry.Key)
			if err != nil {
				return models.CopyResult{}, err
			}
			for _, item := range items {
				rel := strings.TrimLeft(strings.TrimPrefix(item.Key, entry.Key), "/")
				copies = append(copies, copyPair{
					source: item.Key,
					target: fmt.Sprintf("%s%s/%s", destination, entry.Name, rel),
				})
			}
		} else {
			copies = append(copies, copyPair{
				source: entry.Key,
				target: destination + entry.Name,
			})
		}
	}
	for _, pair := range copies {
		if pair.source == pair.target {
			return models.CopyResult{}, errors.New("目标目录与源目录相同，请选择其它 OSS 目录")
		}
	}

	total := len(copies)
	var completed atomic.Int64
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex

	for _, pair := range copies {
		wg.Add(1)
		sem <- struct{}{}
		go func(p copyPair) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := c.CopyKey(ctx, p.source, p.target); err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
				return
			}
			cur := int(completed.Add(1))
			if onProgress != nil {
				onProgress(cur, total, p.target)
			}
		}(pair)
	}
	wg.Wait()
	if firstErr != nil {
		return models.CopyResult{}, firstErr
	}
	return models.CopyResult{ObjectCount: total}, nil
}

// DeleteEntries recursively deletes files and folders using concurrent batch delete.
func (c *Client) DeleteEntries(
	ctx context.Context,
	entries []models.ObjectEntry,
	onProgress func(current, total int, detail string),
) (models.DeleteResult, error) {
	type folderTarget struct {
		prefix string
		name   string
	}
	fileKeys := make([]string, 0)
	folders := make([]folderTarget, 0)
	for _, entry := range entries {
		if entry.IsFolder {
			prefix := entry.Key
			if prefix != "" && !strings.HasSuffix(prefix, "/") {
				prefix += "/"
			}
			folders = append(folders, folderTarget{prefix: prefix, name: entry.Name})
		} else if entry.Key != "" {
			fileKeys = append(fileKeys, entry.Key)
		}
	}

	concurrency := c.settings.UploadConcurrency
	if concurrency < 2 {
		concurrency = 2
	} else if concurrency > 8 {
		concurrency = 8
	}

	workCtx, cancelWork := context.WithCancel(ctx)
	defer cancelWork()

	var discovered atomic.Int64
	discovered.Store(int64(len(fileKeys)))
	var deleted atomic.Int64
	var listingDone atomic.Bool
	listingDone.Store(len(folders) == 0)

	batches := make(chan []string, concurrency*2)

	var prodErr error
	var consErr error
	var consErrMu sync.Mutex
	setConsErr := func(err error) {
		if err == nil {
			return
		}
		consErrMu.Lock()
		if consErr == nil {
			consErr = err
		}
		consErrMu.Unlock()
	}

	var consWG sync.WaitGroup
	for range concurrency {
		consWG.Add(1)
		go func() {
			defer consWG.Done()
			for batch := range batches {
				if workCtx.Err() != nil {
					setConsErr(errors.New(Canceled))
					return
				}
				if err := c.DeleteKeysBatch(workCtx, batch); err != nil {
					cancelWork()
					setConsErr(err)
					return
				}
				done := int(deleted.Add(int64(len(batch))))
				found := int(discovered.Load())
				finishedListing := listingDone.Load()
				progressTotal := found
				if finishedListing {
					if done > progressTotal {
						progressTotal = done
					}
				} else {
					if done+1 > progressTotal {
						progressTotal = done + 1
					}
				}
				detail := fmt.Sprintf("已删除 %d 个对象", done)
				if !finishedListing {
					detail = fmt.Sprintf("已删除 %d 个对象（扫描中…）", done)
				}
				if onProgress != nil {
					onProgress(done, progressTotal, detail)
				}
			}
		}()
	}

	// Producer runs in current goroutine and closes batches channel when done.
	sendBatch := func(batch []string) bool {
		select {
		case <-workCtx.Done():
			prodErr = errors.New(Canceled)
			return false
		case batches <- batch:
			return true
		}
	}

	ok := true
	for i := 0; i < len(fileKeys) && ok; i += maxDeleteBatch {
		end := min(i+maxDeleteBatch, len(fileKeys))
		chunk := slices.Clone(fileKeys[i:end])
		ok = sendBatch(chunk)
	}

	for _, folder := range folders {
		if !ok {
			break
		}
		if workCtx.Err() != nil {
			prodErr = errors.New(Canceled)
			ok = false
			break
		}
		done := int(deleted.Load())
		found := int(discovered.Load())
		progressTotal := 0
		if found > 0 {
			progressTotal = max(found, done+1)
		}
		if onProgress != nil {
			onProgress(done, progressTotal, fmt.Sprintf("正在扫描 %s…", folder.name))
		}

		continuation := ""
		for {
			if workCtx.Err() != nil {
				prodErr = errors.New(Canceled)
				ok = false
				break
			}
			keys, next, err := c.listKeyPageForDelete(workCtx, folder.prefix, continuation)
			if err != nil {
				cancelWork()
				prodErr = err
				ok = false
				break
			}
			if len(keys) > 0 {
				totalFound := int(discovered.Add(int64(len(keys))))
				doneNow := int(deleted.Load())
				if onProgress != nil {
					onProgress(
						doneNow,
						max(totalFound, doneNow+1),
						fmt.Sprintf("已删除 %d 个对象（扫描中…）", doneNow),
					)
				}
				for i := 0; i < len(keys); i += maxDeleteBatch {
					end := min(i+maxDeleteBatch, len(keys))
					if !sendBatch(slices.Clone(keys[i:end])) {
						ok = false
						break
					}
				}
				if !ok {
					break
				}
			}
			if next == "" {
				break
			}
			continuation = next
		}
	}

	listingDone.Store(true)
	close(batches)
	consWG.Wait()

	if ctx.Err() != nil {
		return models.DeleteResult{}, errors.New(Canceled)
	}
	if prodErr != nil && prodErr.Error() != Canceled {
		return models.DeleteResult{}, prodErr
	}
	if consErr != nil && consErr.Error() != Canceled {
		return models.DeleteResult{}, consErr
	}
	if prodErr != nil {
		return models.DeleteResult{}, prodErr
	}
	if consErr != nil {
		return models.DeleteResult{}, consErr
	}

	objectCount := int(deleted.Load())
	if objectCount > 0 && onProgress != nil {
		onProgress(objectCount, objectCount, fmt.Sprintf("已删除 %d 个对象", objectCount))
	}
	return models.DeleteResult{ObjectCount: objectCount}, nil
}

func (c *Client) send(
	ctx context.Context,
	method string,
	endpoint string,
	key string,
	query []queryParam,
	body requestBody,
	contentType string,
) (*http.Response, *Failure) {
	return c.sendWithHeaders(ctx, method, endpoint, key, query, body, contentType, nil)
}

func (c *Client) sendWithHeaders(
	ctx context.Context,
	method string,
	endpoint string,
	key string,
	query []queryParam,
	body requestBody,
	contentType string,
	extraHeaders http.Header,
) (*http.Response, *Failure) {
	attempts := int(c.settings.RetryCount) + 1
	var lastFailure *Failure
	for attempt := range attempts {
		if ctx.Err() != nil {
			return nil, cancelledFailure()
		}
		resp, fail := c.sendOnce(ctx, method, endpoint, key, query, body, contentType, extraHeaders)
		if fail == nil {
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return resp, nil
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			parsed := parseFailure(resp.StatusCode, string(raw))
			if attempt+1 < attempts && (resp.StatusCode >= 500 || resp.StatusCode == 429) {
				lastFailure = parsed
				if !sleepContext(ctx, time.Duration(250*(attempt+1))*time.Millisecond) {
					return nil, cancelledFailure()
				}
				continue
			}
			return nil, parsed
		}
		if ctx.Err() != nil || fail.Code == Canceled {
			return nil, cancelledFailure()
		}
		if attempt+1 < attempts {
			lastFailure = fail
			if !sleepContext(ctx, time.Duration(250*(attempt+1))*time.Millisecond) {
				return nil, cancelledFailure()
			}
			continue
		}
		return nil, fail
	}
	if lastFailure != nil {
		return nil, lastFailure
	}
	return nil, transportFailure("请求失败")
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

type progressReader struct {
	file    *os.File
	limited io.Reader
	sent    uint64
	onBytes func(uint64)
}

func (r *progressReader) Read(p []byte) (int, error) {
	n, err := r.limited.Read(p)
	if n > 0 {
		r.sent += uint64(n)
		if r.onBytes != nil {
			r.onBytes(r.sent)
		}
	}
	return n, err
}

func (r *progressReader) Close() error {
	return r.file.Close()
}

func (c *Client) sendOnce(
	ctx context.Context,
	method string,
	endpoint string,
	key string,
	query []queryParam,
	body requestBody,
	contentType string,
	extraHeaders http.Header,
) (*http.Response, *Failure) {
	reqURL, encodedPath, encodedQuery, host, err := c.buildURL(endpoint, key, query)
	if err != nil {
		return nil, transportFailure(err.Error())
	}
	normalizedEp := strings.ToLower(normalizeEndpoint(endpoint))
	region, ok := signingRegion(normalizedEp, c.bucket.RegionCode)
	if !ok {
		return nil, &Failure{
			Status:  0,
			Code:    "OSS_REGION_REQUIRED",
			Message: "请在资源桶设置中选择实际地域，以使用 OSS V4 签名。",
		}
	}

	timestamp := time.Now().UTC().Format("20060102T150405Z")
	headers := http.Header{}
	for k, vals := range extraHeaders {
		for _, v := range vals {
			headers.Add(k, v)
		}
	}
	if c.bucket.RequestPayer {
		headers.Set("x-oss-request-payer", "requester")
	}
	if contentType != "" {
		headers.Set("Content-Type", contentType)
	}
	headers.Set("x-oss-date", timestamp)
	headers.Set("x-oss-content-sha256", unsignedPayload)

	canonicalURI := "/" + c.bucket.Name + encodedPath
	canonicalReq := canonicalRequest(method, canonicalURI, encodedQuery, headers)
	authorization := authorizationV4(c.credential, region, timestamp, canonicalReq)
	headers.Set("Authorization", authorization)
	headers.Set("User-Agent", "OSS-Studio-MyGo/1.0")

	var bodyReader io.Reader
	switch body.kind {
	case 1:
		bodyReader = bytes.NewReader(body.data)
	case 2:
		if body.onBytes != nil {
			body.onBytes(0)
		}
		file, openErr := os.Open(body.path)
		if openErr != nil {
			return nil, transportFailure(openErr.Error())
		}
		bodyReader = &progressReader{
			file:    file,
			limited: io.LimitReader(file, body.size),
			onBytes: body.onBytes,
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, reqURL, bodyReader)
	if err != nil {
		if closer, ok := bodyReader.(io.Closer); ok {
			_ = closer.Close()
		}
		return nil, transportFailure(err.Error())
	}
	req.Host = host
	// Ensure exact encoded path is sent on the wire without double-encoding.
	req.URL.RawPath = encodedPath
	req.URL.RawQuery = encodedQuery
	req.Header = headers
	req.ContentLength = body.contentLength()
	if body.kind == 2 {
		// Prevent Go from buffering or retrying closed file streams internally.
		req.GetBody = nil
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, cancelledFailure()
		}
		return nil, networkFailure(err, host)
	}
	return resp, nil
}

func (c *Client) buildURL(
	endpoint string,
	key string,
	query []queryParam,
) (rawURL string, encodedPath string, encodedQuery string, host string, err error) {
	ep := normalizeEndpoint(endpoint)
	host = c.hostFor(ep)
	scheme := "http"
	if c.bucket.UseHttps {
		scheme = "https"
	}
	if key == "" {
		encodedPath = "/"
	} else {
		encodedPath = "/" + uriEncode(strings.TrimLeft(key, "/"), false)
	}
	if hasDotPathSegment(key) {
		return "", "", "", "", errors.New("请求路径被 URL 规范化，无法安全访问该 OSS 对象。")
	}

	pairs := make([]queryParam, len(query))
	for i, q := range query {
		pairs[i] = queryParam{
			name:  uriEncode(q.name, true),
			value: uriEncode(q.value, true),
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].name != pairs[j].name {
			return pairs[i].name < pairs[j].name
		}
		return pairs[i].value < pairs[j].value
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		if p.value == "" {
			parts[i] = p.name
		} else {
			parts[i] = p.name + "=" + p.value
		}
	}
	encodedQuery = strings.Join(parts, "&")
	if encodedQuery == "" {
		rawURL = fmt.Sprintf("%s://%s%s", scheme, host, encodedPath)
	} else {
		rawURL = fmt.Sprintf("%s://%s%s?%s", scheme, host, encodedPath, encodedQuery)
	}
	parsed, parseErr := url.Parse(rawURL)
	if parseErr != nil {
		return "", "", "", "", parseErr
	}
	if parsed.EscapedPath() != encodedPath {
		return "", "", "", "", errors.New("请求路径被 URL 规范化，无法安全访问该 OSS 对象。")
	}
	return rawURL, encodedPath, encodedQuery, host, nil
}

func hasDotPathSegment(key string) bool {
	if key == "" {
		return false
	}
	for _, seg := range strings.Split(strings.TrimLeft(key, "/"), "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func canonicalRequest(method, uri, query string, headers http.Header) string {
	type headerPair struct {
		name  string
		value string
	}
	signed := make([]headerPair, 0, len(headers))
	for name, values := range headers {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "x-oss-") || lower == "content-type" || lower == "content-md5" {
			for _, v := range values {
				signed = append(signed, headerPair{name: lower, value: strings.TrimSpace(v)})
			}
		}
	}
	sort.Slice(signed, func(i, j int) bool {
		return signed[i].name < signed[j].name
	})
	var b strings.Builder
	for _, h := range signed {
		b.WriteString(h.name)
		b.WriteByte(':')
		b.WriteString(h.value)
		b.WriteByte('\n')
	}
	// OSS expects two empty lines before the payload when AdditionalHeaders is omitted.
	return fmt.Sprintf("%s\n%s\n%s\n%s\n\n%s", method, uri, query, b.String(), unsignedPayload)
}

func authorizationV4(credential models.StoredCredential, region, timestamp, canonicalReq string) string {
	date := timestamp[:8]
	scope := fmt.Sprintf("%s/%s/oss/aliyun_v4_request", date, region)
	reqHash := sha256.Sum256([]byte(canonicalReq))
	stringToSign := fmt.Sprintf("%s\n%s\n%s\n%x", signatureVersion, timestamp, scope, reqHash)

	secret := "aliyun_v4" + credential.AccessKeySecret
	dateKey := hmacSHA256([]byte(secret), date)
	regionKey := hmacSHA256(dateKey, region)
	serviceKey := hmacSHA256(regionKey, "oss")
	signingKey := hmacSHA256(serviceKey, "aliyun_v4_request")
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))

	return fmt.Sprintf(
		"%s Credential=%s/%s,Signature=%s",
		signatureVersion,
		credential.AccessKeyID,
		scope,
		signature,
	)
}

func hmacSHA256(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(value))
	return mac.Sum(nil)
}

func signingRegion(endpoint, configuredRegion string) (string, bool) {
	if region, ok := endpointRegion(endpoint); ok {
		return region, true
	}
	trimmed := strings.TrimSpace(configuredRegion)
	if trimmed == "" {
		return "", false
	}
	return trimmed, true
}

func endpointRegion(endpoint string) (string, bool) {
	var label string
	switch {
	case strings.HasSuffix(endpoint, ".oss.aliyuncs.com"):
		label = strings.TrimSuffix(endpoint, ".oss.aliyuncs.com")
	case strings.HasSuffix(endpoint, ".aliyuncs.com") && strings.HasPrefix(endpoint, "oss-"):
		label = strings.TrimPrefix(strings.TrimSuffix(endpoint, ".aliyuncs.com"), "oss-")
	default:
		return "", false
	}
	region := strings.TrimSuffix(label, "-internal")
	area, locality, found := strings.Cut(region, "-")
	if !found || len(area) != 2 || locality == "" || area == "xa" {
		return "", false
	}
	for i := 0; i < len(area); i++ {
		if area[i] < 'a' || area[i] > 'z' {
			return "", false
		}
	}
	for i := 0; i < len(region); i++ {
		ch := region[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-') {
			return "", false
		}
	}
	return region, true
}

func normalizeEndpoint(value string) string {
	s := strings.TrimSpace(value)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	return strings.TrimRight(s, "/")
}

func uriEncode(value string, encodeSlash bool) string {
	var b strings.Builder
	b.Grow(len(value))
	const hexDigits = "0123456789ABCDEF"
	for i := 0; i < len(value); i++ {
		ch := value[i]
		isUnreserved := (ch >= 'A' && ch <= 'Z') ||
			(ch >= 'a' && ch <= 'z') ||
			(ch >= '0' && ch <= '9') ||
			ch == '-' || ch == '_' || ch == '.' || ch == '~'
		if isUnreserved || (!encodeSlash && ch == '/') {
			b.WriteByte(ch)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[ch>>4])
			b.WriteByte(hexDigits[ch&0x0F])
		}
	}
	return b.String()
}

func relativeName(key, prefix string) string {
	return strings.TrimPrefix(key, prefix)
}

func formatSize(size uint64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	value := float64(size)
	unit := 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%.0f %s", value, units[unit])
	}
	amount := strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", value), "0"), ".")
	return fmt.Sprintf("%s %s", amount, units[unit])
}

func contentTypeForPath(localPath string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(localPath), "."))
	switch ext {
	case "json":
		return "application/json"
	case "xml":
		return "application/xml"
	case "html", "htm":
		return "text/html; charset=utf-8"
	case "css":
		return "text/css; charset=utf-8"
	case "js", "mjs", "cjs":
		return "text/javascript; charset=utf-8"
	case "csv":
		return "text/csv; charset=utf-8"
	case "svg":
		return "image/svg+xml; charset=utf-8"
	case "txt", "md", "log", "yaml", "yml", "toml", "ini":
		return "text/plain; charset=utf-8"
	case "png":
		return "image/png"
	case "jpg", "jpeg":
		return "image/jpeg"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	case "bmp":
		return "image/bmp"
	case "ico":
		return "image/x-icon"
	case "pdf":
		return "application/pdf"
	default:
		return "application/octet-stream"
	}
}

// TextContentType returns the UTF-8 content type for a text object key.
func TextContentType(key string) string {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(key), "."))
	switch ext {
	case "json":
		return "application/json; charset=utf-8"
	case "xml":
		return "application/xml; charset=utf-8"
	case "html", "htm":
		return "text/html; charset=utf-8"
	case "css":
		return "text/css; charset=utf-8"
	case "js", "mjs", "cjs":
		return "text/javascript; charset=utf-8"
	case "csv":
		return "text/csv; charset=utf-8"
	case "svg":
		return "image/svg+xml; charset=utf-8"
	default:
		return "text/plain; charset=utf-8"
	}
}

func sanitizeSegment(segment string) string {
	if segment == "." || segment == ".." {
		return "_" + segment
	}
	var b strings.Builder
	for _, r := range segment {
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			b.WriteByte('_')
		default:
			if unicode.IsControl(r) {
				b.WriteByte('_')
			} else {
				b.WriteRune(r)
			}
		}
	}
	trimmed := strings.TrimRight(strings.TrimSpace(b.String()), ". ")
	if trimmed == "" {
		return "_"
	}
	return trimmed
}

func uniqueDownloadPath(requested string, reserved map[string]struct{}) string {
	lower := strings.ToLower(requested)
	if _, exists := os.Stat(requested); os.IsNotExist(exists) {
		if _, taken := reserved[lower]; !taken {
			reserved[lower] = struct{}{}
			return requested
		}
	}
	parent := filepath.Dir(requested)
	ext := filepath.Ext(requested)
	base := filepath.Base(requested)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem = "download"
	}
	for suffix := 2; suffix < 10000; suffix++ {
		candidate := filepath.Join(parent, fmt.Sprintf("%s (%d)%s", stem, suffix, ext))
		candLower := strings.ToLower(candidate)
		if _, exists := os.Stat(candidate); os.IsNotExist(exists) {
			if _, taken := reserved[candLower]; !taken {
				reserved[candLower] = struct{}{}
				return candidate
			}
		}
	}
	return requested
}

type uploadPair struct {
	path string
	key  string
}

func collectUploads(prefix string, paths []string) []uploadPair {
	normalized := models.NormalizePrefix(prefix)
	seen := make(map[string]struct{})
	uploads := make([]uploadPair, 0, len(paths))
	for _, p := range paths {
		lower := strings.ToLower(p)
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			name := filepath.Base(p)
			if name != "" && name != "." {
				uploads = append(uploads, uploadPair{
					path: p,
					key:  normalized + name,
				})
			}
			continue
		}
		dirName := filepath.Base(p)
		if dirName == "" || dirName == "." {
			dirName = "upload"
		}
		_ = filepath.WalkDir(p, func(current string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(p, current)
			if err != nil {
				return nil
			}
			rel = filepath.ToSlash(rel)
			uploads = append(uploads, uploadPair{
				path: current,
				key:  fmt.Sprintf("%s%s/%s", normalized, dirName, rel),
			})
			return nil
		})
	}
	return uploads
}

func parseFailure(status int, text string) *Failure {
	type errorBody struct {
		Code     string `xml:"Code"`
		Message  string `xml:"Message"`
		Endpoint string `xml:"Endpoint"`
	}
	var body errorBody
	if err := xml.Unmarshal([]byte(text), &body); err == nil && (body.Code != "" || body.Message != "") {
		return &Failure{
			Status:   status,
			Code:     body.Code,
			Message:  body.Message,
			Endpoint: body.Endpoint,
		}
	}
	code := http.StatusText(status)
	if code == "" {
		code = "HTTP_ERROR"
	}
	runes := []rune(text)
	if len(runes) > 500 {
		runes = runes[:500]
	}
	return &Failure{
		Status:  status,
		Code:    code,
		Message: string(runes),
	}
}

func transportFailure(message string) *Failure {
	return &Failure{
		Status:  0,
		Code:    "NETWORK_ERROR",
		Message: message,
	}
}

func networkFailure(err error, host string) *Failure {
	reason := "网络请求失败"
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		reason = "连接超时"
	} else if errors.Is(err, context.DeadlineExceeded) {
		reason = "连接超时"
	} else {
		var opErr *net.OpError
		if errors.As(err, &opErr) && opErr.Op == "dial" {
			reason = "无法建立连接"
		}
	}

	detail := deepestErrorMessage(err)
	host = strings.TrimSpace(host)
	var message string
	switch {
	case host != "" && detail != "":
		message = fmt.Sprintf("无法访问 %s（%s：%s）。请检查网络、代理或防火墙后重试。", host, reason, detail)
	case host != "":
		message = fmt.Sprintf("无法访问 %s（%s）。请检查网络、代理或防火墙后重试。", host, reason)
	case detail != "":
		message = fmt.Sprintf("%s：%s。请检查网络、代理或防火墙后重试。", reason, detail)
	default:
		message = fmt.Sprintf("%s。请检查网络、代理或防火墙后重试。", reason)
	}
	return &Failure{
		Status:  0,
		Code:    "NETWORK_ERROR",
		Message: message,
	}
}

func deepestErrorMessage(err error) string {
	// Strip *url.Error wrapper so request URLs / query strings never leak into user messages.
	var deepest error
	cur := err
	for cur != nil {
		if urlErr, ok := cur.(*url.Error); ok {
			cur = urlErr.Err
			continue
		}
		deepest = cur
		cur = errors.Unwrap(cur)
	}
	if deepest == nil {
		return ""
	}
	text := strings.TrimSpace(deepest.Error())
	if text == "" {
		return ""
	}
	// Extra safety: never leak raw URL schemes.
	if strings.Contains(text, "http://") || strings.Contains(text, "https://") {
		return ""
	}
	flattened := strings.NewReplacer("\r", " ", "\n", " ").Replace(text)
	runes := []rune(flattened)
	if len(runes) > 160 {
		return string(runes[:160]) + "…"
	}
	return flattened
}

func parseFailureDetail(err error) *Failure {
	return &Failure{
		Status:  0,
		Code:    "RESPONSE_ERROR",
		Message: err.Error(),
	}
}

func cancelledFailure() *Failure {
	return &Failure{
		Status:  0,
		Code:    Canceled,
		Message: "操作已取消",
	}
}

func redirectRegion(endpoint, currentEndpoint string) (string, string, bool) {
	ep := normalizeEndpoint(endpoint)
	cur := normalizeEndpoint(currentEndpoint)
	if ep == "" || strings.EqualFold(ep, cur) {
		return "", "", false
	}
	region, ok := endpointRegion(strings.ToLower(ep))
	if !ok {
		return "", "", false
	}
	return ep, region, true
}

type listBucketResultXML struct {
	IsTruncated           bool              `xml:"IsTruncated"`
	NextContinuationToken string            `xml:"NextContinuationToken"`
	Contents              []listedObjectXML `xml:"Contents"`
	CommonPrefixes        []commonPrefixXML `xml:"CommonPrefixes"`
}

type listedObjectXML struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	Size         uint64 `xml:"Size"`
	StorageClass string `xml:"StorageClass"`
}

type commonPrefixXML struct {
	Prefix string `xml:"Prefix"`
}

type batchDeleteResultXML struct {
	Errors []batchDeleteErrorXML `xml:"Error"`
}

type batchDeleteErrorXML struct {
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func buildDeleteBatchXML(keys []string) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><Delete><Quiet>true</Quiet>`)
	for _, key := range keys {
		b.WriteString("<Object><Key>")
		for _, ch := range key {
			switch ch {
			case '&':
				b.WriteString("&amp;")
			case '<':
				b.WriteString("&lt;")
			case '>':
				b.WriteString("&gt;")
			case '"':
				b.WriteString("&quot;")
			case '\'':
				b.WriteString("&apos;")
			default:
				b.WriteRune(ch)
			}
		}
		b.WriteString("</Key></Object>")
	}
	b.WriteString("</Delete>")
	return []byte(b.String())
}
