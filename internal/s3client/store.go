package s3client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithy "github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/daviribeiro/kura/internal/config"
)

const (
	metaEncryptedKey            = "kura-encrypted"
	metaPlaintextSHA256         = "kura-sha256"
	defaultChunkSizeMB          = 32
	defaultMultipartConcurrency = 2
	bytesPerMegabyte            = 1024 * 1024
	maxThrottledReadSize        = 32 * 1024
)

// MultipartUpload describes an in-progress S3/R2 multipart upload.
type MultipartUpload struct {
	Key       string
	UploadID  string
	Initiated time.Time
}

// ObjectMeta holds metadata for a remote S3 object.
type ObjectMeta struct {
	Key             string
	Size            int64
	ETag            string
	Encrypted       bool
	PlaintextSHA256 string
	LastModified    time.Time
}

// PutInput configures an object upload.
type PutInput struct {
	Key                       string
	Body                      io.Reader
	Size                      int64 // -1 if unknown (e.g. encrypted stream)
	StorageClass              string
	Encrypted                 bool
	PlaintextSHA256           string
	OnProgress                func(bytesTransferred int64)
	BandwidthLimitBytesPerSec int64 // 0 = unlimited
}

// ObjectStore defines the S3-compatible object storage operations used by Kura.
type ObjectStore interface {
	HeadBucket(ctx context.Context) error
	PutObject(ctx context.Context, in PutInput) error
	GetObject(ctx context.Context, key string) (io.ReadCloser, ObjectMeta, error)
	HeadObject(ctx context.Context, key string) (*ObjectMeta, error) // nil, nil if NotFound
	DeleteObject(ctx context.Context, key string) error
	ListObjects(ctx context.Context, prefix string) ([]ObjectMeta, error)
	ListMultipartUploads(ctx context.Context, prefix string) ([]MultipartUpload, error)
	AbortMultipartUpload(ctx context.Context, key, uploadID string) error
}

// ProgressReader wraps an io.Reader and reports cumulative bytes read.
type ProgressReader struct {
	r          io.Reader
	onProgress func(int64)
	total      int64
}

// NewProgressReader creates a ProgressReader that invokes onProgress with cumulative bytes read.
func NewProgressReader(r io.Reader, onProgress func(int64)) *ProgressReader {
	return &ProgressReader{
		r:          r,
		onProgress: onProgress,
	}
}

// Read implements io.Reader and triggers the progress callback when bytes are read.
func (p *ProgressReader) Read(buf []byte) (int, error) {
	n, err := p.r.Read(buf)
	if n > 0 {
		p.total += int64(n)
		if p.onProgress != nil {
			p.onProgress(p.total)
		}
	}
	return n, err
}

// RateLimitedReader wraps an io.Reader and paces reads to stay within bytesPerSec.
type RateLimitedReader struct {
	ctx         context.Context
	r           io.Reader
	bytesPerSec int64
	start       time.Time
	readBytes   int64
}

// NewRateLimitedReader returns an io.Reader limited to bytesPerSec, or r directly if bytesPerSec <= 0.
func NewRateLimitedReader(ctx context.Context, r io.Reader, bytesPerSec int64) io.Reader {
	if bytesPerSec <= 0 {
		return r
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return &RateLimitedReader{
		ctx:         ctx,
		r:           r,
		bytesPerSec: bytesPerSec,
	}
}

// Read implements io.Reader, capping chunk sizes and sleeping as needed to honor bytesPerSec.
func (r *RateLimitedReader) Read(buf []byte) (int, error) {
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	default:
	}

	if r.start.IsZero() {
		r.start = time.Now()
	}

	maxChunk := maxThrottledReadSize
	if r.bytesPerSec < int64(maxChunk) {
		maxChunk = int(r.bytesPerSec)
	}
	if len(buf) > maxChunk {
		buf = buf[:maxChunk]
	}

	n, err := r.r.Read(buf)
	if n > 0 {
		r.readBytes += int64(n)
		expected := time.Duration(float64(r.readBytes) / float64(r.bytesPerSec) * float64(time.Second))
		if wait := expected - time.Since(r.start); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-r.ctx.Done():
				timer.Stop()
				return n, r.ctx.Err()
			}
		}
	}
	return n, err
}

// S3Store implements ObjectStore backed by aws-sdk-go-v2 S3 client.
type S3Store struct {
	client              *s3.Client
	target              config.TargetConfig
	bucket              string
	chunkSizeMB         int
	defaultStorageClass string
}

// NewS3Store creates an S3Store configured for the given TargetConfig (including R2 endpoints).
func NewS3Store(ctx context.Context, target config.TargetConfig) (*S3Store, error) {
	loadOpts := []func(*awsconfig.LoadOptions) error{
		awsconfig.WithRegion(target.EffectiveRegion()),
		awsconfig.WithRequestChecksumCalculation(aws.RequestChecksumCalculationWhenRequired),
		awsconfig.WithResponseChecksumValidation(aws.ResponseChecksumValidationWhenRequired),
	}
	if target.AWSProfile != "" {
		loadOpts = append(loadOpts, awsconfig.WithSharedConfigProfile(target.AWSProfile))
	}

	cfg, err := awsconfig.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, err
	}

	endpoint := target.EffectiveEndpoint()
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
		o.UsePathStyle = target.ForcePathStyle
	})

	chunkMB := target.MultipartChunkSizeMB
	if chunkMB <= 0 {
		chunkMB = defaultChunkSizeMB
	}

	return &S3Store{
		client:              client,
		target:              target,
		bucket:              target.Bucket,
		chunkSizeMB:         chunkMB,
		defaultStorageClass: target.StorageClass,
	}, nil
}

// HeadBucket verifies that the configured bucket exists and is accessible.
func (s *S3Store) HeadBucket(ctx context.Context) error {
	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{
		Bucket: aws.String(s.bucket),
	})
	return err
}

// PutObject uploads an object using single-PUT for small known-size files or multipart upload otherwise.
func (s *S3Store) PutObject(ctx context.Context, in PutInput) error {
	sc := in.StorageClass
	if sc == "" {
		sc = s.defaultStorageClass
	}
	mappedSC := mapStorageClass(sc)
	if s.target.IsR2() && mappedSC != "" && mappedSC != types.StorageClassStandard && mappedSC != types.StorageClassStandardIa {
		return fmt.Errorf("R2 only supports STANDARD or STANDARD_IA storage class, got %q", sc)
	}

	src := in.Body
	if in.BandwidthLimitBytesPerSec > 0 {
		src = NewRateLimitedReader(ctx, src, in.BandwidthLimitBytesPerSec)
	}
	body := NewProgressReader(src, in.OnProgress)

	putIn := &s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(in.Key),
		Body:   body,
		Metadata: map[string]string{
			metaEncryptedKey:    strconv.FormatBool(in.Encrypted),
			metaPlaintextSHA256: in.PlaintextSHA256,
		},
	}
	if mappedSC != "" {
		putIn.StorageClass = mappedSC
	}

	partSize := int64(s.chunkSizeMB) * bytesPerMegabyte
	if in.Size >= 0 && in.Size < partSize {
		putIn.ContentLength = aws.Int64(in.Size)
		_, err := s.client.PutObject(ctx, putIn, s3.WithAPIOptions(
			v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware,
		))
		return err
	}

	uploader := manager.NewUploader(s.client, func(u *manager.Uploader) {
		u.PartSize = partSize
		u.Concurrency = defaultMultipartConcurrency
		u.LeavePartsOnError = false
	})
	_, err := uploader.Upload(ctx, putIn)
	return err
}

// GetObject downloads an object and returns its body stream and metadata.
func (s *S3Store) GetObject(ctx context.Context, key string) (io.ReadCloser, ObjectMeta, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, ObjectMeta{}, err
	}

	return out.Body, metaFromHeaders(key, out.ContentLength, out.ETag, out.LastModified, out.Metadata), nil
}

// HeadObject fetches object metadata, returning (nil, nil) if the object does not exist.
func (s *S3Store) HeadObject(ctx context.Context, key string) (*ObjectMeta, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		if isNotFoundError(err) {
			return nil, nil
		}
		return nil, err
	}

	meta := metaFromHeaders(key, out.ContentLength, out.ETag, out.LastModified, out.Metadata)
	return &meta, nil
}

// DeleteObject removes an object from the bucket.
func (s *S3Store) DeleteObject(ctx context.Context, key string) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	return err
}

// ListObjects lists all objects matching the given key prefix.
func (s *S3Store) ListObjects(ctx context.Context, prefix string) ([]ObjectMeta, error) {
	paginator := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket),
		Prefix: aws.String(prefix),
	})

	var results []ObjectMeta
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, obj := range page.Contents {
			results = append(results, ObjectMeta{
				Key:          aws.ToString(obj.Key),
				Size:         aws.ToInt64(obj.Size),
				ETag:         strings.Trim(aws.ToString(obj.ETag), `"`),
				LastModified: aws.ToTime(obj.LastModified),
			})
		}
	}
	return results, nil
}

// ListMultipartUploads lists all in-progress multipart uploads under prefix.
func (s *S3Store) ListMultipartUploads(ctx context.Context, prefix string) ([]MultipartUpload, error) {
	input := &s3.ListMultipartUploadsInput{
		Bucket: aws.String(s.bucket),
	}
	if prefix != "" {
		input.Prefix = aws.String(prefix)
	}

	var results []MultipartUpload
	paginator := s3.NewListMultipartUploadsPaginator(s.client, input)
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, up := range page.Uploads {
			results = append(results, MultipartUpload{
				Key:       aws.ToString(up.Key),
				UploadID:  aws.ToString(up.UploadId),
				Initiated: aws.ToTime(up.Initiated),
			})
		}
	}
	return results, nil
}

// AbortMultipartUpload aborts an incomplete multipart upload to free remote storage.
func (s *S3Store) AbortMultipartUpload(ctx context.Context, key, uploadID string) error {
	_, err := s.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(key),
		UploadId: aws.String(uploadID),
	})
	return err
}

func metaFromHeaders(key string, contentLength *int64, etag *string, lastModified *time.Time, metadata map[string]string) ObjectMeta {
	return ObjectMeta{
		Key:             key,
		Size:            aws.ToInt64(contentLength),
		ETag:            strings.Trim(aws.ToString(etag), `"`),
		Encrypted:       metadata[metaEncryptedKey] == "true",
		PlaintextSHA256: metadata[metaPlaintextSHA256],
		LastModified:    aws.ToTime(lastModified),
	}
}

func isNotFoundError(err error) bool {
	var notFound *types.NotFound
	if errors.As(err, &notFound) {
		return true
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		code := apiErr.ErrorCode()
		if code == "NotFound" || code == "NoSuchKey" {
			return true
		}
	}
	var respErr *smithyhttp.ResponseError
	if errors.As(err, &respErr) && respErr.HTTPStatusCode() == http.StatusNotFound {
		return true
	}
	return false
}

func mapStorageClass(sc string) types.StorageClass {
	if sc == "" {
		return ""
	}
	return types.StorageClass(strings.ToUpper(sc))
}
