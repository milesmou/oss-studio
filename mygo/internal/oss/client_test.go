package oss

import (
	"bufio"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"oss-studio/internal/models"
)

func TestUploadReportsBytesDuringRequestAndResetsOnRetry(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	endpoint := ln.Addr().String()
	const size int64 = 12 * 1024 * 1024

	serverDone := make(chan error, 1)
	go func() {
		defer close(serverDone)
		for _, status := range []string{"500 Internal Server Error", "200 OK"} {
			conn, err := ln.Accept()
			if err != nil {
				serverDone <- err
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			reader := bufio.NewReader(conn)
			var contentLength int64 = -1
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					conn.Close()
					serverDone <- err
					return
				}
				if line == "\r\n" {
					break
				}
				lower := strings.ToLower(line)
				if after, ok := strings.CutPrefix(lower, "content-length:"); ok {
					contentLength, _ = strconv.ParseInt(strings.TrimSpace(after), 10, 64)
				}
			}
			if contentLength != size {
				conn.Close()
				serverDone <- fmt.Errorf("expected content-length %d, got %d", size, contentLength)
				return
			}
			// Stall the socket so the streaming progress timer can elapse.
			time.Sleep(300 * time.Millisecond)
			n, err := io.Copy(io.Discard, io.LimitReader(reader, size))
			if err != nil || n != size {
				conn.Close()
				serverDone <- fmt.Errorf("expected %d body bytes, got %d (err=%v)", size, n, err)
				return
			}
			_, _ = fmt.Fprintf(conn, "HTTP/1.1 %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", status)
			conn.Close()
		}
	}()

	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "upload.bin")
	f, err := os.Create(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	bucket := models.DefaultBucketProfile()
	bucket.Name = "demo"
	bucket.Endpoint = endpoint
	bucket.RegionCode = "cn-hangzhou"
	bucket.EndpointMode = "Cname"
	bucket.UseHttps = false

	client := &Client{
		bucket: bucket,
		credential: models.StoredCredential{
			AccessKeyID:     "test-id",
			AccessKeySecret: "test-secret",
		},
		settings: models.OssSettings{
			UploadConcurrency:     3,
			DownloadConcurrency:   3,
			RequestTimeoutSeconds: 5,
			RetryCount:            1,
		},
		httpClient: &http.Client{
			Transport: &http.Transport{},
			Timeout:   5 * time.Second,
		},
	}

	type update struct {
		completed int
		sent      uint64
		total     uint64
	}
	var mu sync.Mutex
	var updates []update

	res, err := client.UploadPaths(context.Background(), []string{filePath}, "", func(completed, _ int, _ string, b models.UploadBytes) {
		mu.Lock()
		updates = append(updates, update{completed: completed, sent: b.Sent, total: b.Total})
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("UploadPaths failed: %v", err)
	}
	if err := <-serverDone; err != nil {
		t.Fatalf("server error: %v", err)
	}

	if res.FileCount != 1 {
		t.Fatalf("expected file count 1, got %d", res.FileCount)
	}
	if len(updates) == 0 || updates[0] != (update{0, 0, uint64(size)}) {
		t.Fatalf("unexpected first update: %+v", updates)
	}
	hasPartial := false
	hasReset := false
	for i, u := range updates {
		if u.completed == 0 && u.sent > 0 && u.sent < uint64(size) {
			hasPartial = true
		}
		if i > 0 && updates[i-1] == (update{0, uint64(size), uint64(size)}) && u == (update{0, 0, uint64(size)}) {
			hasReset = true
		}
	}
	if !hasPartial {
		t.Fatalf("expected partial byte progress update, got %+v", updates)
	}
	if !hasReset {
		t.Fatalf("expected byte reset on retry, got %+v", updates)
	}
	if updates[len(updates)-1] != (update{1, uint64(size), uint64(size)}) {
		t.Fatalf("unexpected last update: %+v", updates[len(updates)-1])
	}
}

func TestEncodesObjectKeysWithoutDoubleEncoding(t *testing.T) {
	got := uriEncode("目录/a b+1.txt", false)
	want := "%E7%9B%AE%E5%BD%95/a%20b%2B1.txt"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestNormalizesEndpointAndPrefix(t *testing.T) {
	if got := normalizeEndpoint(" https://oss-cn-hangzhou.aliyuncs.com/ "); got != "oss-cn-hangzhou.aliyuncs.com" {
		t.Fatalf("normalizeEndpoint = %q", got)
	}
	if got := models.NormalizePrefix(" /foo/bar "); got != "foo/bar/" {
		t.Fatalf("NormalizePrefix = %q", got)
	}
	if got := models.NormalizePrefix("/"); got != "" {
		t.Fatalf("NormalizePrefix(/) = %q", got)
	}
}

func TestSanitizesTraversalSegments(t *testing.T) {
	if got := sanitizeSegment(".."); got != "_.." {
		t.Fatalf("got %q", got)
	}
	if got := sanitizeSegment("a:b?.txt"); got != "a_b_.txt" {
		t.Fatalf("got %q", got)
	}
	if got := sanitizeSegment(" "); got != "_" {
		t.Fatalf("got %q", got)
	}
}

func TestParsesRedirectRegion(t *testing.T) {
	ep, reg, ok := redirectRegion("oss-cn-shanghai.aliyuncs.com", "oss-cn-hangzhou.aliyuncs.com")
	if !ok || ep != "oss-cn-shanghai.aliyuncs.com" || reg != "cn-shanghai" {
		t.Fatalf("unexpected redirectRegion result: %q %q %v", ep, reg, ok)
	}
	if _, _, ok := redirectRegion("oss-cn-shanghai.aliyuncs.com", "oss-cn-shanghai.aliyuncs.com"); ok {
		t.Fatal("expected false when endpoint is unchanged")
	}
}

func TestFormatsSizes(t *testing.T) {
	cases := map[uint64]string{
		0:          "0 B",
		1024:       "1 KB",
		1536:       "1.5 KB",
		10 * 1024:  "10 KB",
		100 * 1024: "100 KB",
	}
	for in, want := range cases {
		if got := formatSize(in); got != want {
			t.Fatalf("formatSize(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestParsesNamespacedListObjectsV2Response(t *testing.T) {
	raw := `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://doc.oss-cn-hangzhou.aliyuncs.com">
  <Name>demo</Name>
  <Prefix>photos/</Prefix>
  <IsTruncated>true</IsTruncated>
  <NextContinuationToken>next/token+1=</NextContinuationToken>
  <Contents>
    <Key>photos/a b.jpg</Key>
    <LastModified>2026-11-20T02:03:04.000Z</LastModified>
    <Size>2048</Size>
    <StorageClass>Standard</StorageClass>
  </Contents>
  <CommonPrefixes><Prefix>photos/2026/</Prefix></CommonPrefixes>
</ListBucketResult>`
	var parsed listBucketResultXML
	if err := xml.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if !parsed.IsTruncated || parsed.NextContinuationToken != "next/token+1=" {
		t.Fatalf("unexpected pagination: %+v", parsed)
	}
	if len(parsed.Contents) != 1 || parsed.Contents[0].Key != "photos/a b.jpg" || parsed.Contents[0].Size != 2048 {
		t.Fatalf("unexpected contents: %+v", parsed.Contents)
	}
	if len(parsed.CommonPrefixes) != 1 || parsed.CommonPrefixes[0].Prefix != "photos/2026/" {
		t.Fatalf("unexpected common prefixes: %+v", parsed.CommonPrefixes)
	}
}

func TestCopySourceEncodesSlashesAndUnicode(t *testing.T) {
	got := uriEncode("目录/a b.txt", true)
	want := "%E7%9B%AE%E5%BD%95%2Fa%20b.txt"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSignsListObjectsWithAllEncodedQueryParameters(t *testing.T) {
	bucket := models.DefaultBucketProfile()
	bucket.ID = "bucket-test"
	bucket.Name = "demo"
	bucket.RegionCode = "cn-hangzhou"
	bucket.Endpoint = "oss-cn-hangzhou.aliyuncs.com"

	client, err := NewClient(
		bucket,
		models.StoredCredential{
			AccessKeyID:     "test-id",
			AccessKeySecret: "test-secret",
		},
		models.DefaultOssSettings(),
	)
	if err != nil {
		t.Fatal(err)
	}

	query := []queryParam{
		{name: "prefix", value: "photos/目录/"},
		{name: "delimiter", value: "/"},
		{name: "list-type", value: "2"},
		{name: "max-keys", value: "999"},
		{name: "continuation-token", value: "next/page"},
	}
	_, encodedPath, encodedQuery, host, err := client.buildURL("oss-cn-hangzhou.aliyuncs.com", "", query)
	if err != nil {
		t.Fatal(err)
	}
	if host != "demo.oss-cn-hangzhou.aliyuncs.com" {
		t.Fatalf("host = %q", host)
	}
	wantQuery := "continuation-token=next%2Fpage&delimiter=%2F&list-type=2&max-keys=999&prefix=photos%2F%E7%9B%AE%E5%BD%95%2F"
	if encodedQuery != wantQuery {
		t.Fatalf("query = %q, want %q", encodedQuery, wantQuery)
	}

	timestamp := "20250411T064124Z"
	headers := http.Header{}
	headers.Set("x-oss-date", timestamp)
	headers.Set("x-oss-content-sha256", unsignedPayload)
	headers.Set("x-oss-request-payer", "requester")
	uri := "/demo" + encodedPath
	req := canonicalRequest(http.MethodGet, uri, encodedQuery, headers)
	gotAuth := authorizationV4(client.credential, "cn-hangzhou", timestamp, req)
	wantAuth := "OSS4-HMAC-SHA256 Credential=test-id/20250411/cn-hangzhou/oss/aliyun_v4_request,Signature=7e1b593017e0afce3a0f63a780c5f1be32e81739e4563de885c9c6f7a026355b"
	if gotAuth != wantAuth {
		t.Fatalf("auth = %q\nwant = %q", gotAuth, wantAuth)
	}

	_, objPath, _, _, err := client.buildURL("oss-cn-hangzhou.aliyuncs.com", "photos/目录/a b.jpg", nil)
	if err != nil {
		t.Fatal(err)
	}
	if objPath != "/photos/%E7%9B%AE%E5%BD%95/a%20b.jpg" {
		t.Fatalf("objPath = %q", objPath)
	}
	if _, _, _, _, err := client.buildURL("oss-cn-hangzhou.aliyuncs.com", "photos/../a.jpg", nil); err == nil {
		t.Fatal("expected error for path traversal segment")
	}
}

func TestResolvesSigningRegion(t *testing.T) {
	check := func(ep, cfg, want string, wantOK bool) {
		got, ok := signingRegion(ep, cfg)
		if ok != wantOK || got != want {
			t.Fatalf("signingRegion(%q, %q) = (%q, %v), want (%q, %v)", ep, cfg, got, ok, want, wantOK)
		}
	}
	check("oss-cn-shenzhen.aliyuncs.com", "", "cn-shenzhen", true)
	check("oss-ap-southeast-1-internal.aliyuncs.com", "cn-shenzhen", "ap-southeast-1", true)
	check("cn-shenzhen.oss.aliyuncs.com", "", "cn-shenzhen", true)
	check("oss.example.com", " cn-shenzhen ", "cn-shenzhen", true)
	check("oss-accelerate.aliyuncs.com", "cn-shenzhen", "cn-shenzhen", true)
	check("oss.example.com", "", "", false)
}

func TestNetworkFailuresReportHostWithoutRequestURL(t *testing.T) {
	proxyURL, _ := url.Parse("http://127.0.0.1:1")
	httpClient := &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
		},
		Timeout: 2 * time.Second,
	}
	_, err := httpClient.Get("https://demo.oss-cn-hangzhou.aliyuncs.com/?prefix=secret&continuation-token=hidden")
	if err == nil {
		t.Fatal("expected loopback proxy error")
	}
	message := networkFailure(err, "demo.oss-cn-hangzhou.aliyuncs.com").Error()
	if !strings.HasPrefix(message, "NETWORK_ERROR:") {
		t.Fatalf("expected NETWORK_ERROR prefix, got %q", message)
	}
	if !strings.Contains(message, "demo.oss-cn-hangzhou.aliyuncs.com") {
		t.Fatalf("expected host in message, got %q", message)
	}
	for _, forbidden := range []string{"prefix=", "continuation-token", "http://", "https://"} {
		if strings.Contains(message, forbidden) {
			t.Fatalf("message leaked %q: %q", forbidden, message)
		}
	}
}

func TestBuildDeleteBatchXMLEscapesSpecialCharacters(t *testing.T) {
	xmlStr := string(buildDeleteBatchXML([]string{`dir/a&b<c>"'d.txt`}))
	if !strings.Contains(xmlStr, "<Quiet>true</Quiet>") {
		t.Fatalf("missing Quiet flag: %s", xmlStr)
	}
	if !strings.Contains(xmlStr, "<Object><Key>dir/a&amp;b&lt;c&gt;&quot;&apos;d.txt</Key></Object>") {
		t.Fatalf("unexpected escaped xml: %s", xmlStr)
	}
}

func TestDeleteEntriesUsesBatchDeleteAndStreamsFolderPages(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	endpoint := ln.Addr().String()

	var batchMu sync.Mutex
	var recordedBatches []string
	serverErr := make(chan error, 1)

	go func() {
		defer close(serverErr)
		for range 4 {
			conn, err := ln.Accept()
			if err != nil {
				serverErr <- err
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			reader := bufio.NewReader(conn)
			reqLine, err := reader.ReadString('\n')
			if err != nil {
				conn.Close()
				serverErr <- err
				return
			}
			var contentLength int
			var contentMD5, timestamp, payloadHash, authorization string
			for {
				line, err := reader.ReadString('\n')
				if err != nil || line == "\r\n" {
					break
				}
				k, v, ok := strings.Cut(line, ":")
				if !ok {
					continue
				}
				val := strings.TrimSpace(v)
				switch strings.ToLower(k) {
				case "content-length":
					contentLength, _ = strconv.Atoi(val)
				case "content-md5":
					contentMD5 = val
				case "x-oss-date":
					timestamp = val
				case "x-oss-content-sha256":
					payloadHash = val
				case "authorization":
					authorization = val
				}
			}
			body := make([]byte, contentLength)
			if contentLength > 0 {
				if _, err := io.ReadFull(reader, body); err != nil {
					conn.Close()
					serverErr <- err
					return
				}
			}

			if strings.HasPrefix(reqLine, "GET ") {
				var reply string
				if strings.Contains(reqLine, "continuation-token=page2") {
					reply = `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult>
  <IsTruncated>false</IsTruncated>
  <Contents><Key>dir/c.txt</Key><Size>10</Size><StorageClass>Standard</StorageClass></Contents>
  <Contents><Key>dir/d&amp;e.txt</Key><Size>20</Size><StorageClass>Standard</StorageClass></Contents>
</ListBucketResult>`
				} else {
					reply = `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult>
  <IsTruncated>true</IsTruncated>
  <NextContinuationToken>page2</NextContinuationToken>
  <Contents><Key>dir/</Key><Size>0</Size><StorageClass>Standard</StorageClass></Contents>
  <Contents><Key>dir/a.txt</Key><Size>10</Size><StorageClass>Standard</StorageClass></Contents>
  <Contents><Key>dir/b.txt</Key><Size>20</Size><StorageClass>Standard</StorageClass></Contents>
</ListBucketResult>`
				}
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/xml\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(reply), reply)
			} else if strings.HasPrefix(reqLine, "POST /?delete ") {
				sum := md5.Sum(body)
				expectedMD5 := base64.StdEncoding.EncodeToString(sum[:])
				if contentMD5 != expectedMD5 {
					conn.Close()
					serverErr <- fmt.Errorf("md5 mismatch: %q != %q", contentMD5, expectedMD5)
					return
				}
				if payloadHash != unsignedPayload {
					conn.Close()
					serverErr <- fmt.Errorf("payloadHash = %q", payloadHash)
					return
				}
				canonical := fmt.Sprintf(
					"POST\n/demo/\ndelete\ncontent-md5:%s\ncontent-type:application/xml\nx-oss-content-sha256:UNSIGNED-PAYLOAD\nx-oss-date:%s\n\n\nUNSIGNED-PAYLOAD",
					expectedMD5,
					timestamp,
				)
				expectedAuth := authorizationV4(
					models.StoredCredential{AccessKeyID: "test-id", AccessKeySecret: "test-secret"},
					"cn-hangzhou",
					timestamp,
					canonical,
				)
				if authorization != expectedAuth {
					conn.Close()
					serverErr <- fmt.Errorf("auth mismatch:\ngot:  %s\nwant: %s", authorization, expectedAuth)
					return
				}
				batchMu.Lock()
				recordedBatches = append(recordedBatches, string(body))
				batchMu.Unlock()
				reply := "<DeleteResult></DeleteResult>"
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/xml\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(reply), reply)
			} else {
				conn.Close()
				serverErr <- fmt.Errorf("unexpected request: %s", reqLine)
				return
			}
			conn.Close()
		}
	}()

	bucket := models.DefaultBucketProfile()
	bucket.Name = "demo"
	bucket.Endpoint = endpoint
	bucket.RegionCode = "cn-hangzhou"
	bucket.EndpointMode = "Cname"
	bucket.UseHttps = false

	client := &Client{
		bucket: bucket,
		credential: models.StoredCredential{
			AccessKeyID:     "test-id",
			AccessKeySecret: "test-secret",
		},
		settings: models.OssSettings{
			UploadConcurrency:     3,
			DownloadConcurrency:   3,
			RequestTimeoutSeconds: 5,
			RetryCount:            0,
		},
		httpClient: &http.Client{
			Transport: &http.Transport{},
			Timeout:   5 * time.Second,
		},
	}

	type prog struct {
		current int
		total   int
		detail  string
	}
	var progMu sync.Mutex
	var progress []prog

	res, err := client.DeleteEntries(context.Background(), []models.ObjectEntry{
		{
			Name:     "dir",
			IsFolder: true,
			Key:      "dir/",
		},
	}, func(current, total int, detail string) {
		progMu.Lock()
		progress = append(progress, prog{current: current, total: total, detail: detail})
		progMu.Unlock()
	})
	if err != nil {
		t.Fatalf("DeleteEntries failed: %v", err)
	}
	if err := <-serverErr; err != nil {
		t.Fatalf("server error: %v", err)
	}

	if res.ObjectCount != 5 {
		t.Fatalf("expected 5 deleted objects, got %d", res.ObjectCount)
	}
	if len(recordedBatches) != 2 {
		t.Fatalf("expected 2 batches, got %d", len(recordedBatches))
	}
	combined := strings.Join(recordedBatches, "\n")
	for _, wantKey := range []string{"<Key>dir/</Key>", "<Key>dir/a.txt</Key>", "<Key>dir/b.txt</Key>", "<Key>dir/c.txt</Key>", "<Key>dir/d&amp;e.txt</Key>"} {
		if !strings.Contains(combined, wantKey) {
			t.Fatalf("missing %s in batches:\n%s", wantKey, combined)
		}
	}
	hasScanning := false
	for _, p := range progress {
		if strings.Contains(p.detail, "正在扫描") {
			hasScanning = true
		}
	}
	if !hasScanning {
		t.Fatalf("expected scanning progress, got %+v", progress)
	}
	last := progress[len(progress)-1]
	if last.current != 5 || last.total != 5 {
		t.Fatalf("unexpected final progress: %+v", last)
	}
}
