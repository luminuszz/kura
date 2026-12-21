package s3client

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/daviribeiro/kura/internal/config"
)

var _ ObjectStore = (*S3Store)(nil)

func TestProgressReader(t *testing.T) {
	data := []byte("hello, kura progress reader!")
	var updates []int64

	pr := NewProgressReader(bytes.NewReader(data), func(n int64) {
		updates = append(updates, n)
	})

	buf := make([]byte, 8)
	var got []byte
	for {
		n, err := pr.Read(buf)
		if n > 0 {
			got = append(got, buf[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("unexpected read error: %v", err)
		}
	}

	if !bytes.Equal(got, data) {
		t.Fatalf("got %q, want %q", got, data)
	}
	if len(updates) == 0 {
		t.Fatal("expected progress updates, got none")
	}
	if updates[len(updates)-1] != int64(len(data)) {
		t.Fatalf("final progress = %d, want %d", updates[len(updates)-1], len(data))
	}
	for i := 1; i < len(updates); i++ {
		if updates[i] < updates[i-1] {
			t.Fatalf("progress decreased: %v", updates)
		}
	}

	// Nil callback must not panic.
	nilPR := NewProgressReader(bytes.NewReader(data), nil)
	out, err := io.ReadAll(nilPR)
	if err != nil {
		t.Fatalf("nil callback read error: %v", err)
	}
	if !bytes.Equal(out, data) {
		t.Fatalf("nil callback got %q, want %q", out, data)
	}
}

func TestRateLimitedReader_UnlimitedReturnsOriginal(t *testing.T) {
	orig := bytes.NewReader([]byte("unlimited"))
	if got := NewRateLimitedReader(context.Background(), orig, 0); got != orig {
		t.Fatalf("bytesPerSec=0: expected original reader, got %T", got)
	}
	if got := NewRateLimitedReader(context.Background(), orig, -100); got != orig {
		t.Fatalf("bytesPerSec=-100: expected original reader, got %T", got)
	}
}

func TestRateLimitedReader_ThrottlesReads(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 20*1024) // 20 KiB
	limit := int64(100 * 1024)                    // 100 KiB/s -> ~200ms expected

	r := NewRateLimitedReader(context.Background(), bytes.NewReader(payload), limit)

	start := time.Now()
	got, err := io.ReadAll(r)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("io.ReadAll failed: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("read %d bytes, want %d bytes with identical content", len(got), len(payload))
	}
	if elapsed < 100*time.Millisecond {
		t.Fatalf("expected throttled read to take >= 100ms, took %v", elapsed)
	}
}

func TestRateLimitedReader_RespectsContextCancel(t *testing.T) {
	// Pre-cancelled context should fail immediately.
	cancelledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()

	rPre := NewRateLimitedReader(cancelledCtx, bytes.NewReader(bytes.Repeat([]byte("a"), 1024)), 100)
	buf := make([]byte, 16)
	if _, err := rPre.Read(buf); err != context.Canceled {
		t.Fatalf("pre-cancelled Read err = %v, want %v", err, context.Canceled)
	}

	// Context cancelled during throttle sleep should abort promptly.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	// 10 KiB at 1 KiB/s would take ~10s without cancellation.
	payload := bytes.Repeat([]byte("b"), 10*1024)
	r := NewRateLimitedReader(ctx, bytes.NewReader(payload), 1024)

	start := time.Now()
	_, err := io.ReadAll(r)
	elapsed := time.Since(start)
	if err != context.DeadlineExceeded {
		t.Fatalf("cancelled ReadAll err = %v, want %v", err, context.DeadlineExceeded)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("expected prompt cancellation, took %v", elapsed)
	}
}

func TestS3Store_PutObject_BandwidthLimit(t *testing.T) {
	var gotBody []byte
	store, _ := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("ETag", `"etag-throttled"`)
		w.WriteHeader(http.StatusOK)
	})

	payload := bytes.Repeat([]byte("z"), 20*1024) // 20 KiB
	start := time.Now()
	err := store.PutObject(context.Background(), PutInput{
		Key:                       "throttled.bin",
		Body:                      bytes.NewReader(payload),
		Size:                      int64(len(payload)),
		BandwidthLimitBytesPerSec: 100 * 1024, // 100 KiB/s -> ~200ms
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("PutObject failed: %v", err)
	}
	if !bytes.Equal(gotBody, payload) {
		t.Fatalf("uploaded body len = %d, want %d", len(gotBody), len(payload))
	}
	if elapsed < 100*time.Millisecond {
		t.Fatalf("expected throttled PutObject to take >= 100ms, took %v", elapsed)
	}
}

func TestMapStorageClass(t *testing.T) {
	cases := []struct {
		in   string
		want types.StorageClass
	}{
		{"STANDARD", types.StorageClassStandard},
		{"STANDARD_IA", types.StorageClassStandardIa},
		{"REDUCED_REDUNDANCY", types.StorageClassReducedRedundancy},
		{"ONEZONE_IA", types.StorageClassOnezoneIa},
		{"INTELLIGENT_TIERING", types.StorageClassIntelligentTiering},
		{"GLACIER", types.StorageClassGlacier},
		{"DEEP_ARCHIVE", types.StorageClassDeepArchive},
		{"GLACIER_IR", types.StorageClassGlacierIr},
		{"EXPRESS_ONEZONE", types.StorageClassExpressOnezone},
		{"CUSTOM_CLASS", types.StorageClass("CUSTOM_CLASS")},
		{"", types.StorageClass("")},
	}

	for _, tc := range cases {
		if got := mapStorageClass(tc.in); got != tc.want {
			t.Errorf("mapStorageClass(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestS3Store_PutObject_RejectsInvalidR2StorageClass(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "test-access-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret-key")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	var reqCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount++
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	store, err := NewS3Store(context.Background(), config.TargetConfig{
		Name:           "r2-test",
		Bucket:         "test-bucket",
		R2AccountID:    "acct123",
		Endpoint:       srv.URL,
		ForcePathStyle: true,
		StorageClass:   "STANDARD",
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}

	err = store.PutObject(context.Background(), PutInput{
		Key:          "file.bin",
		Body:         strings.NewReader("payload"),
		Size:         7,
		StorageClass: "GLACIER",
	})
	if err == nil {
		t.Fatal("PutObject expected error for GLACIER on R2, got nil")
	}
	if reqCount != 0 {
		t.Fatalf("expected 0 HTTP requests on invalid R2 storage class, got %d", reqCount)
	}

	// Also reject invalid default storage class when PutInput.StorageClass is empty.
	glacierStore, err := NewS3Store(context.Background(), config.TargetConfig{
		Name:           "r2-glacier-default",
		Bucket:         "test-bucket",
		R2AccountID:    "acct123",
		Endpoint:       srv.URL,
		ForcePathStyle: true,
		StorageClass:   "GLACIER",
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}
	err = glacierStore.PutObject(context.Background(), PutInput{
		Key:  "file.bin",
		Body: strings.NewReader("payload"),
		Size: 7,
	})
	if err == nil {
		t.Fatal("PutObject expected error for default GLACIER on R2, got nil")
	}
	if reqCount != 0 {
		t.Fatalf("expected 0 HTTP requests on invalid default R2 storage class, got %d", reqCount)
	}

	// Valid R2 storage class should succeed.
	err = store.PutObject(context.Background(), PutInput{
		Key:          "file.bin",
		Body:         strings.NewReader("payload"),
		Size:         7,
		StorageClass: "STANDARD_IA",
	})
	if err != nil {
		t.Fatalf("PutObject failed for STANDARD_IA on R2: %v", err)
	}
	if reqCount != 1 {
		t.Fatalf("expected 1 HTTP request for valid R2 storage class, got %d", reqCount)
	}
}

func TestNewS3Store_R2Config(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")

	target := config.TargetConfig{
		Name:                 "r2-test",
		Bucket:               "my-bucket",
		R2AccountID:          "acct123",
		ForcePathStyle:       true,
		MultipartChunkSizeMB: 16,
		StorageClass:         "STANDARD_IA",
	}

	store, err := NewS3Store(context.Background(), target)
	if err != nil {
		t.Fatalf("NewS3Store failed: %v", err)
	}

	opts := store.client.Options()
	if opts.Region != "auto" {
		t.Errorf("Region = %q, want %q", opts.Region, "auto")
	}
	if opts.BaseEndpoint == nil || *opts.BaseEndpoint != "https://acct123.r2.cloudflarestorage.com" {
		t.Errorf("BaseEndpoint = %v, want https://acct123.r2.cloudflarestorage.com", opts.BaseEndpoint)
	}
	if !opts.UsePathStyle {
		t.Error("UsePathStyle = false, want true")
	}
}

func newTestStore(t *testing.T, handler http.HandlerFunc) (*S3Store, *httptest.Server) {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", "test-access-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret-key")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	target := config.TargetConfig{
		Name:                 "test",
		Bucket:               "test-bucket",
		Endpoint:             srv.URL,
		Region:               "auto",
		ForcePathStyle:       true,
		MultipartChunkSizeMB: 5,
		StorageClass:         "STANDARD",
	}

	store, err := NewS3Store(context.Background(), target)
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}
	return store, srv
}

func assertNoForbiddenHeaders(t *testing.T, h http.Header) {
	t.Helper()
	forbidden := []string{
		"X-Amz-Server-Side-Encryption",
		"X-Amz-Acl",
		"X-Amz-Tagging",
		"X-Amz-Object-Lock-Mode",
	}
	for _, key := range forbidden {
		if v := h.Get(key); v != "" {
			t.Errorf("forbidden header %s present with value %q", key, v)
		}
	}
}

func TestS3Store_HeadBucket(t *testing.T) {
	var status int
	store, _ := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || r.URL.Path != "/test-bucket" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
	})

	status = http.StatusOK
	if err := store.HeadBucket(context.Background()); err != nil {
		t.Fatalf("HeadBucket expected nil, got %v", err)
	}

	status = http.StatusNotFound
	if err := store.HeadBucket(context.Background()); err == nil {
		t.Fatal("HeadBucket expected error on 404, got nil")
	}
}

func TestS3Store_PutObject_SmallFile(t *testing.T) {
	var (
		gotMethod  string
		gotPath    string
		gotHeaders http.Header
		gotBody    []byte
		reqCount   int
	)

	store, _ := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		reqCount++
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotHeaders = r.Header.Clone()
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("ETag", `"etag-small"`)
		w.WriteHeader(http.StatusOK)
	})

	payload := []byte("small file content for kura")
	var lastProgress int64
	err := store.PutObject(context.Background(), PutInput{
		Key:             "dir/small.txt",
		Body:            bytes.NewReader(payload),
		Size:            int64(len(payload)),
		StorageClass:    "STANDARD_IA",
		Encrypted:       true,
		PlaintextSHA256: "abc123sha",
		OnProgress: func(n int64) {
			lastProgress = n
		},
	})
	if err != nil {
		t.Fatalf("PutObject failed: %v", err)
	}

	if reqCount != 1 {
		t.Fatalf("expected 1 single PUT request, got %d", reqCount)
	}
	if gotMethod != http.MethodPut || gotPath != "/test-bucket/dir/small.txt" {
		t.Fatalf("unexpected request: %s %s", gotMethod, gotPath)
	}
	if !bytes.Equal(gotBody, payload) {
		t.Fatalf("uploaded body = %q, want %q", gotBody, payload)
	}
	if lastProgress != int64(len(payload)) {
		t.Errorf("lastProgress = %d, want %d", lastProgress, len(payload))
	}
	if got := gotHeaders.Get("X-Amz-Meta-Kura-Encrypted"); got != "true" {
		t.Errorf("X-Amz-Meta-Kura-Encrypted = %q, want %q", got, "true")
	}
	if got := gotHeaders.Get("X-Amz-Meta-Kura-Sha256"); got != "abc123sha" {
		t.Errorf("X-Amz-Meta-Kura-Sha256 = %q, want %q", got, "abc123sha")
	}
	if got := gotHeaders.Get("X-Amz-Storage-Class"); got != "STANDARD_IA" {
		t.Errorf("X-Amz-Storage-Class = %q, want %q", got, "STANDARD_IA")
	}
	assertNoForbiddenHeaders(t, gotHeaders)
}

func TestS3Store_PutObject_UnknownSizeUsesMultipart(t *testing.T) {
	var (
		mu            sync.Mutex
		sawCreate     bool
		sawUploadPart bool
		sawComplete   bool
		createHeaders http.Header
		parts         = make(map[string][]byte)
	)

	store, _ := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		q := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && q.Has("uploads"):
			sawCreate = true
			createHeaders = r.Header.Clone()
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>test-bucket</Bucket><Key>enc.bin</Key><UploadId>up-1</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && q.Get("uploadId") == "up-1":
			sawUploadPart = true
			data, _ := io.ReadAll(r.Body)
			partNum := q.Get("partNumber")
			parts[partNum] = data
			w.Header().Set("ETag", fmt.Sprintf(`"part-%s"`, partNum))
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && q.Get("uploadId") == "up-1":
			sawComplete = true
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><Bucket>test-bucket</Bucket><Key>enc.bin</Key><ETag>"final"</ETag></CompleteMultipartUploadResult>`)
		default:
			t.Errorf("unexpected multipart request: %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
			w.WriteHeader(http.StatusBadRequest)
		}
	})

	payload := bytes.Repeat([]byte("a"), 5*1024*1024+10)
	var lastProgress int64
	err := store.PutObject(context.Background(), PutInput{
		Key:             "enc.bin",
		Body:            bytes.NewReader(payload),
		Size:            -1,
		StorageClass:    "STANDARD",
		Encrypted:       false,
		PlaintextSHA256: "deadbeef",
		OnProgress: func(n int64) {
			lastProgress = n
		},
	})
	if err != nil {
		t.Fatalf("PutObject multipart failed: %v", err)
	}

	if !sawCreate || !sawUploadPart || !sawComplete {
		t.Fatalf("multipart lifecycle incomplete: create=%v part=%v complete=%v", sawCreate, sawUploadPart, sawComplete)
	}
	var reassembled []byte
	for i := 1; i <= len(parts); i++ {
		reassembled = append(reassembled, parts[fmt.Sprintf("%d", i)]...)
	}
	if !bytes.Equal(reassembled, payload) {
		t.Fatalf("uploaded parts len = %d, want %d", len(reassembled), len(payload))
	}
	if lastProgress != int64(len(payload)) {
		t.Errorf("lastProgress = %d, want %d", lastProgress, len(payload))
	}
	if got := createHeaders.Get("X-Amz-Meta-Kura-Encrypted"); got != "false" {
		t.Errorf("X-Amz-Meta-Kura-Encrypted = %q, want %q", got, "false")
	}
	if got := createHeaders.Get("X-Amz-Meta-Kura-Sha256"); got != "deadbeef" {
		t.Errorf("X-Amz-Meta-Kura-Sha256 = %q, want %q", got, "deadbeef")
	}
	assertNoForbiddenHeaders(t, createHeaders)
}

func TestS3Store_GetObject(t *testing.T) {
	lastMod := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	body := "downloaded-payload"

	store, _ := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/test-bucket/foo/bar.txt" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		w.Header().Set("ETag", `"etag-get"`)
		w.Header().Set("Last-Modified", lastMod.Format(http.TimeFormat))
		w.Header().Set("X-Amz-Meta-Kura-Encrypted", "true")
		w.Header().Set("X-Amz-Meta-Kura-Sha256", "sha256hex")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	})

	rc, meta, err := store.GetObject(context.Background(), "foo/bar.txt")
	if err != nil {
		t.Fatalf("GetObject failed: %v", err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(got) != body {
		t.Errorf("body = %q, want %q", string(got), body)
	}
	if meta.Key != "foo/bar.txt" {
		t.Errorf("Key = %q, want %q", meta.Key, "foo/bar.txt")
	}
	if meta.Size != int64(len(body)) {
		t.Errorf("Size = %d, want %d", meta.Size, len(body))
	}
	if meta.ETag != "etag-get" {
		t.Errorf("ETag = %q, want %q", meta.ETag, "etag-get")
	}
	if !meta.Encrypted {
		t.Error("Encrypted = false, want true")
	}
	if meta.PlaintextSHA256 != "sha256hex" {
		t.Errorf("PlaintextSHA256 = %q, want %q", meta.PlaintextSHA256, "sha256hex")
	}
	if !meta.LastModified.Equal(lastMod) {
		t.Errorf("LastModified = %v, want %v", meta.LastModified, lastMod)
	}
}

func TestS3Store_HeadObject(t *testing.T) {
	lastMod := time.Date(2026, 4, 2, 8, 30, 0, 0, time.UTC)

	store, _ := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("unexpected method: %s", r.Method)
		}
		if r.URL.Path == "/test-bucket/missing.txt" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", "42")
		w.Header().Set("ETag", `"etag-head"`)
		w.Header().Set("Last-Modified", lastMod.Format(http.TimeFormat))
		w.Header().Set("X-Amz-Meta-Kura-Encrypted", "false")
		w.Header().Set("X-Amz-Meta-Kura-Sha256", "headsha")
		w.WriteHeader(http.StatusOK)
	})

	meta, err := store.HeadObject(context.Background(), "missing.txt")
	if err != nil {
		t.Fatalf("HeadObject missing returned error: %v", err)
	}
	if meta != nil {
		t.Fatalf("HeadObject missing expected nil, got %+v", meta)
	}

	meta, err = store.HeadObject(context.Background(), "present.txt")
	if err != nil {
		t.Fatalf("HeadObject present failed: %v", err)
	}
	if meta == nil {
		t.Fatal("HeadObject present returned nil")
	}
	if meta.Key != "present.txt" || meta.Size != 42 || meta.ETag != "etag-head" || meta.Encrypted || meta.PlaintextSHA256 != "headsha" {
		t.Errorf("unexpected meta: %+v", meta)
	}
}

func TestS3Store_DeleteObject(t *testing.T) {
	var gotMethod, gotPath string
	store, _ := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	})

	if err := store.DeleteObject(context.Background(), "old/file.txt"); err != nil {
		t.Fatalf("DeleteObject failed: %v", err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/test-bucket/old/file.txt" {
		t.Errorf("unexpected request: %s %s", gotMethod, gotPath)
	}
}

func TestS3Store_ListObjects(t *testing.T) {
	type listObject struct {
		Key          string `xml:"Key"`
		LastModified string `xml:"LastModified"`
		ETag         string `xml:"ETag"`
		Size         int64  `xml:"Size"`
	}
	type listResult struct {
		XMLName               xml.Name     `xml:"ListBucketResult"`
		Name                  string       `xml:"Name"`
		Prefix                string       `xml:"Prefix"`
		IsTruncated           bool         `xml:"IsTruncated"`
		NextContinuationToken string       `xml:"NextContinuationToken,omitempty"`
		Contents              []listObject `xml:"Contents"`
	}

	store, _ := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/test-bucket" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if got := r.URL.Query().Get("prefix"); got != "docs/" {
			t.Errorf("prefix = %q, want %q", got, "docs/")
		}

		token := r.URL.Query().Get("continuation-token")
		var res listResult
		res.Name = "test-bucket"
		res.Prefix = "docs/"
		if token == "" {
			res.IsTruncated = true
			res.NextContinuationToken = "page-2"
			res.Contents = []listObject{
				{Key: "docs/a.txt", LastModified: "2026-04-01T00:00:00Z", ETag: `"e1"`, Size: 10},
			}
		} else if token == "page-2" {
			res.IsTruncated = false
			res.Contents = []listObject{
				{Key: "docs/b.txt", LastModified: "2026-04-02T00:00:00Z", ETag: `"e2"`, Size: 20},
			}
		}

		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(res)
	})

	objs, err := store.ListObjects(context.Background(), "docs/")
	if err != nil {
		t.Fatalf("ListObjects failed: %v", err)
	}
	if len(objs) != 2 {
		t.Fatalf("len(objs) = %d, want 2", len(objs))
	}
	if objs[0].Key != "docs/a.txt" || objs[0].Size != 10 || objs[0].ETag != "e1" {
		t.Errorf("objs[0] = %+v", objs[0])
	}
	if objs[1].Key != "docs/b.txt" || objs[1].Size != 20 || objs[1].ETag != "e2" {
		t.Errorf("objs[1] = %+v", objs[1])
	}
	if !strings.HasPrefix(objs[0].Key, "docs/") {
		t.Errorf("unexpected prefix: %s", objs[0].Key)
	}
}

func TestS3Store_MultipartUploadsListAndAbort(t *testing.T) {
	type uploadEntry struct {
		Key       string `xml:"Key"`
		UploadId  string `xml:"UploadId"`
		Initiated string `xml:"Initiated"`
	}
	type listMPUResult struct {
		XMLName     xml.Name      `xml:"ListMultipartUploadsResult"`
		Bucket      string        `xml:"Bucket"`
		IsTruncated bool          `xml:"IsTruncated"`
		Upload      []uploadEntry `xml:"Upload"`
	}

	var abortedID string
	store, _ := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/xml")
			_ = xml.NewEncoder(w).Encode(listMPUResult{
				Bucket:      "test-bucket",
				IsTruncated: false,
				Upload: []uploadEntry{
					{Key: "docs/big.mp4", UploadId: "up-123", Initiated: "2026-12-01T00:00:00Z"},
				},
			})
		case http.MethodDelete:
			abortedID = r.URL.Query().Get("uploadId")
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected method: %s", r.Method)
		}
	})

	ups, err := store.ListMultipartUploads(context.Background(), "docs/")
	if err != nil {
		t.Fatalf("ListMultipartUploads: %v", err)
	}
	if len(ups) != 1 || ups[0].Key != "docs/big.mp4" || ups[0].UploadID != "up-123" {
		t.Fatalf("unexpected uploads: %+v", ups)
	}

	if err := store.AbortMultipartUpload(context.Background(), "docs/big.mp4", "up-123"); err != nil {
		t.Fatalf("AbortMultipartUpload: %v", err)
	}
	if abortedID != "up-123" {
		t.Fatalf("expected aborted uploadId=up-123, got %q", abortedID)
	}
}
