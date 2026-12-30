package s3gw_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/minio/minio-go/v7"
	miniocreds "github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/alexdev240/havnbyte/internal/s3gw"
	"github.com/alexdev240/havnbyte/internal/types"
)

type memObj struct {
	data     []byte
	etag     string
	sha256   string
	ct       string
	meta     map[string]string
	modified time.Time
}

type memUpload struct {
	bucket string
	key    string
	ct     string
	meta   map[string]string
	parts  map[int]memObj
	init   time.Time
}

type memBackend struct {
	mu      sync.Mutex
	creds   map[string]string
	grants  map[string]map[string]s3gw.Grant
	buckets map[string]s3gw.BucketInfo
	objects map[string]map[string]memObj
	uploads map[string]*memUpload
	nextID  int
}

func newMemBackend() *memBackend {
	return &memBackend{
		creds: map[string]string{
			"AKFULL": "secret-full-key-1234567890",
			"AKRO":   "secret-ro-key-0987654321",
		},
		grants: map[string]map[string]s3gw.Grant{
			"key-full": {
				"amp":     {CanRead: true, CanWrite: true, CanDelete: true},
				"coolify": {CanRead: true, CanWrite: true, CanDelete: true},
			},
			"key-ro": {
				"amp": {CanRead: true, CanWrite: false, CanDelete: false},
			},
		},
		buckets: map[string]s3gw.BucketInfo{
			"amp":     {Name: "amp", Region: "us-east-1", CreatedAt: time.Now().UTC()},
			"coolify": {Name: "coolify", Region: "us-east-1", CreatedAt: time.Now().UTC()},
		},
		objects: map[string]map[string]memObj{
			"amp":     {},
			"coolify": {},
		},
		uploads: map[string]*memUpload{},
	}
}

func (m *memBackend) LookupCredential(_ context.Context, ak string) (string, string, bool) {
	sec, ok := m.creds[ak]
	if !ok {
		return "", "", false
	}
	if ak == "AKFULL" {
		return "key-full", sec, true
	}
	return "key-ro", sec, true
}

func (m *memBackend) TouchCredential(context.Context, string) {}

func (m *memBackend) CheckGrant(_ context.Context, keyID, bucket string) (s3gw.Grant, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.buckets[bucket]; !ok {
		return s3gw.Grant{}, false, nil
	}
	return m.grants[keyID][bucket], true, nil
}

func (m *memBackend) ListBuckets(_ context.Context, keyID string) ([]s3gw.BucketInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []s3gw.BucketInfo
	for name, b := range m.buckets {
		g := m.grants[keyID][name]
		if g.CanRead || g.CanWrite || g.CanDelete {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *memBackend) HeadBucket(_ context.Context, bucket string) (*s3gw.BucketInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.buckets[bucket]
	if !ok {
		return nil, types.ErrNotFound
	}
	return &b, nil
}

func (m *memBackend) PutObject(_ context.Context, in s3gw.PutInput) (*s3gw.ObjectMeta, error) {
	data, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	md := md5.Sum(data)
	sh := sha256.Sum256(data)
	obj := memObj{
		data:     data,
		etag:     hex.EncodeToString(md[:]),
		sha256:   hex.EncodeToString(sh[:]),
		ct:       in.ContentType,
		meta:     in.Metadata,
		modified: time.Now().UTC(),
	}
	m.mu.Lock()
	m.objects[in.Bucket][in.Key] = obj
	m.mu.Unlock()
	return &s3gw.ObjectMeta{
		Key:          in.Key,
		Size:         int64(len(data)),
		ETag:         obj.etag,
		SHA256Hex:    obj.sha256,
		ContentType:  obj.ct,
		LastModified: obj.modified,
		Metadata:     obj.meta,
		State:        types.GenVerified,
	}, nil
}

func (m *memBackend) HeadObject(_ context.Context, bucket, key string) (*s3gw.ObjectMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objects[bucket][key]
	if !ok {
		return nil, types.ErrNotFound
	}
	return &s3gw.ObjectMeta{
		Key:          key,
		Size:         int64(len(o.data)),
		ETag:         o.etag,
		SHA256Hex:    o.sha256,
		ContentType:  o.ct,
		LastModified: o.modified,
		Metadata:     o.meta,
		State:        types.GenVerified,
	}, nil
}

func (m *memBackend) GetObject(_ context.Context, bucket, key string, rangeStart, rangeEnd int64) (io.ReadCloser, *s3gw.ObjectMeta, int64, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objects[bucket][key]
	if !ok {
		return nil, nil, 0, 0, types.ErrNotFound
	}
	sz := int64(len(o.data))
	start, end := int64(0), sz-1
	if sz == 0 {
		end = 0
	}
	if rangeStart >= 0 || rangeEnd >= 0 {
		if rangeStart >= 0 {
			start = rangeStart
			if rangeEnd >= 0 && rangeEnd < sz {
				end = rangeEnd
			}
		} else {
			start = sz - rangeEnd
			if start < 0 {
				start = 0
			}
		}
		if start >= sz {
			return nil, nil, 0, 0, fmt.Errorf("%w: invalid range", types.ErrInvalidInput)
		}
	}
	slice := o.data
	if sz > 0 {
		slice = o.data[start : end+1]
	}
	return io.NopCloser(bytes.NewReader(slice)), &s3gw.ObjectMeta{
		Key:          key,
		Size:         sz,
		ETag:         o.etag,
		SHA256Hex:    o.sha256,
		ContentType:  o.ct,
		LastModified: o.modified,
		Metadata:     o.meta,
		State:        types.GenVerified,
	}, start, end, nil
}

func (m *memBackend) ListObjects(_ context.Context, in s3gw.ListInput) (*s3gw.ListOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var keys []string
	for k := range m.objects[in.Bucket] {
		if strings.HasPrefix(k, in.Prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := &s3gw.ListOutput{}
	seenPrefix := map[string]bool{}
	for _, k := range keys {
		if in.ContinuationToken != "" && k <= in.ContinuationToken {
			continue
		}
		if in.Delimiter != "" {
			rest := strings.TrimPrefix(k, in.Prefix)
			if idx := strings.Index(rest, in.Delimiter); idx >= 0 {
				cp := in.Prefix + rest[:idx+len(in.Delimiter)]
				if !seenPrefix[cp] {
					seenPrefix[cp] = true
					out.CommonPrefixes = append(out.CommonPrefixes, cp)
				}
				continue
			}
		}
		o := m.objects[in.Bucket][k]
		out.Objects = append(out.Objects, s3gw.ObjectMeta{
			Key:          k,
			Size:         int64(len(o.data)),
			ETag:         o.etag,
			ContentType:  o.ct,
			LastModified: o.modified,
		})
	}
	return out, nil
}

func (m *memBackend) DeleteObject(_ context.Context, bucket, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.objects[bucket][key]; !ok {
		return types.ErrNotFound
	}
	delete(m.objects[bucket], key)
	return nil
}

func (m *memBackend) CreateMultipartUpload(_ context.Context, bucket, key, ct string, meta map[string]string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	id := fmt.Sprintf("up-%d", m.nextID)
	m.uploads[id] = &memUpload{bucket: bucket, key: key, ct: ct, meta: meta, parts: map[int]memObj{}, init: time.Now().UTC()}
	return id, nil
}

func (m *memBackend) UploadPart(_ context.Context, _, _, uploadID string, partNum int, _ int64, body io.Reader) (*s3gw.MultipartPart, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	md := md5.Sum(data)
	etag := hex.EncodeToString(md[:])
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.uploads[uploadID]
	if !ok {
		return nil, fmt.Errorf("%w: upload", types.ErrNotFound)
	}
	now := time.Now().UTC()
	u.parts[partNum] = memObj{data: data, etag: etag, modified: now}
	return &s3gw.MultipartPart{PartNumber: partNum, Size: int64(len(data)), ETag: etag, LastModified: now}, nil
}

func (m *memBackend) ListParts(_ context.Context, _, _, uploadID string, _, _ int) ([]s3gw.MultipartPart, bool, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.uploads[uploadID]
	if !ok {
		return nil, false, 0, fmt.Errorf("%w: upload", types.ErrNotFound)
	}
	var parts []s3gw.MultipartPart
	for num, p := range u.parts {
		parts = append(parts, s3gw.MultipartPart{PartNumber: num, Size: int64(len(p.data)), ETag: p.etag, LastModified: p.modified})
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].PartNumber < parts[j].PartNumber })
	return parts, false, 0, nil
}

func (m *memBackend) ListMultipartUploads(_ context.Context, bucket, _ string, _ int) ([]s3gw.MultipartUploadInfo, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []s3gw.MultipartUploadInfo
	for id, u := range m.uploads {
		if u.bucket == bucket {
			out = append(out, s3gw.MultipartUploadInfo{UploadID: id, Key: u.key, Initiated: u.init})
		}
	}
	return out, false, nil
}

func (m *memBackend) CompleteMultipartUpload(_ context.Context, bucket, key, uploadID string, parts []s3gw.CompletePart) (*s3gw.ObjectMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.uploads[uploadID]
	if !ok {
		return nil, fmt.Errorf("%w: upload", types.ErrNotFound)
	}
	var combined bytes.Buffer
	var etagHash = md5.New()
	for _, p := range parts {
		sp, ok := u.parts[p.PartNumber]
		if !ok || sp.etag != p.ETag {
			return nil, fmt.Errorf("%w: part %d mismatch", types.ErrInvalidInput, p.PartNumber)
		}
		combined.Write(sp.data)
		raw, _ := hex.DecodeString(sp.etag)
		etagHash.Write(raw)
	}
	etag := fmt.Sprintf("%s-%d", hex.EncodeToString(etagHash.Sum(nil)), len(parts))
	now := time.Now().UTC()
	m.objects[bucket][key] = memObj{data: combined.Bytes(), etag: etag, ct: u.ct, meta: u.meta, modified: now}
	delete(m.uploads, uploadID)
	return &s3gw.ObjectMeta{Key: key, Size: int64(combined.Len()), ETag: etag, ContentType: u.ct, LastModified: now, State: types.GenVerified}, nil
}

func (m *memBackend) AbortMultipartUpload(_ context.Context, _, _, uploadID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.uploads[uploadID]; !ok {
		return fmt.Errorf("%w: upload", types.ErrNotFound)
	}
	delete(m.uploads, uploadID)
	return nil
}

func TestAWSSDKv2AndMinIOCompatibility(t *testing.T) {
	be := newMemBackend()
	ts := httptest.NewServer(s3gw.NewServer(be, s3gw.Options{Region: "us-east-1"}))
	defer ts.Close()

	ctx := context.Background()

	// 1. AWS SDK for Go v2
	awsClient := s3.New(s3.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(ts.URL),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider("AKFULL", "secret-full-key-1234567890", ""),
	})

	lb, err := awsClient.ListBuckets(ctx, &s3.ListBucketsInput{})
	if err != nil || len(lb.Buckets) != 2 {
		t.Fatalf("AWS ListBuckets: buckets=%d err=%v", len(lb.Buckets), err)
	}

	payload := bytes.Repeat([]byte("Havnbyte-M0-S3-Compatibility-"), 4000)
	_, err = awsClient.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String("amp"),
		Key:         aws.String("Minecraft/world 1.zip"),
		Body:        bytes.NewReader(payload),
		ContentType: aws.String("application/zip"),
		Metadata:    map[string]string{"instance": "smp"},
	})
	if err != nil {
		t.Fatalf("AWS PutObject: %v", err)
	}

	got, err := awsClient.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String("amp"),
		Key:    aws.String("Minecraft/world 1.zip"),
	})
	if err != nil {
		t.Fatalf("AWS GetObject: %v", err)
	}
	gotBytes, _ := io.ReadAll(got.Body)
	_ = got.Body.Close()
	if !bytes.Equal(gotBytes, payload) {
		t.Fatal("AWS round-trip byte mismatch")
	}

	// Byte range read
	rng, err := awsClient.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String("amp"),
		Key:    aws.String("Minecraft/world 1.zip"),
		Range:  aws.String("bytes=10-29"),
	})
	if err != nil {
		t.Fatalf("AWS GetObject range: %v", err)
	}
	rngBytes, _ := io.ReadAll(rng.Body)
	_ = rng.Body.Close()
	if !bytes.Equal(rngBytes, payload[10:30]) {
		t.Fatalf("AWS range mismatch: got %q want %q", rngBytes, payload[10:30])
	}

	// Multipart upload
	cm, err := awsClient.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String("coolify"),
		Key:    aws.String("databases/app.dmp"),
	})
	if err != nil {
		t.Fatalf("AWS CreateMultipartUpload: %v", err)
	}
	p1Data := bytes.Repeat([]byte("A"), 128*1024)
	p2Data := bytes.Repeat([]byte("B"), 64*1024)
	p1, err := awsClient.UploadPart(ctx, &s3.UploadPartInput{
		Bucket: aws.String("coolify"), Key: aws.String("databases/app.dmp"),
		UploadId: cm.UploadId, PartNumber: aws.Int32(1), Body: bytes.NewReader(p1Data),
	})
	if err != nil {
		t.Fatalf("AWS UploadPart 1: %v", err)
	}
	p2, err := awsClient.UploadPart(ctx, &s3.UploadPartInput{
		Bucket: aws.String("coolify"), Key: aws.String("databases/app.dmp"),
		UploadId: cm.UploadId, PartNumber: aws.Int32(2), Body: bytes.NewReader(p2Data),
	})
	if err != nil {
		t.Fatalf("AWS UploadPart 2: %v", err)
	}
	_, err = awsClient.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: aws.String("coolify"), Key: aws.String("databases/app.dmp"),
		UploadId: cm.UploadId,
		MultipartUpload: &s3types.CompletedMultipartUpload{
			Parts: []s3types.CompletedPart{
				{PartNumber: aws.Int32(1), ETag: p1.ETag},
				{PartNumber: aws.Int32(2), ETag: p2.ETag},
			},
		},
	})
	if err != nil {
		t.Fatalf("AWS CompleteMultipartUpload: %v", err)
	}
	mpGet, err := awsClient.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String("coolify"), Key: aws.String("databases/app.dmp"),
	})
	if err != nil {
		t.Fatalf("AWS GetObject multipart: %v", err)
	}
	mpBytes, _ := io.ReadAll(mpGet.Body)
	_ = mpGet.Body.Close()
	if !bytes.Equal(mpBytes, append(p1Data, p2Data...)) {
		t.Fatal("AWS multipart round-trip mismatch")
	}

	// Presigned GET URL
	ps := s3.NewPresignClient(awsClient)
	pre, err := ps.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String("amp"),
		Key:    aws.String("Minecraft/world 1.zip"),
	}, func(o *s3.PresignOptions) { o.Expires = 5 * time.Minute })
	if err != nil {
		t.Fatalf("PresignGetObject: %v", err)
	}
	resp, err := http.Get(pre.URL)
	if err != nil {
		t.Fatalf("HTTP GET presigned: %v", err)
	}
	preBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(preBytes, payload) {
		t.Fatalf("presigned GET failed: status=%d len=%d", resp.StatusCode, len(preBytes))
	}

	// 2. Read-only grant enforcement
	roClient := s3.New(s3.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(ts.URL),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider("AKRO", "secret-ro-key-0987654321", ""),
	})
	if _, err := roClient.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("amp"), Key: aws.String("denied.txt"), Body: bytes.NewReader([]byte("nope")),
	}); err == nil {
		t.Fatal("expected AccessDenied for read-only key PUT")
	}
	if _, err := roClient.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("coolify")}); err == nil {
		t.Fatal("expected AccessDenied for key without coolify grant")
	}

	// 3. Independent SDK: MinIO Go v7
	endpoint := strings.TrimPrefix(ts.URL, "http://")
	mc, err := minio.New(endpoint, &minio.Options{
		Creds:        miniocreds.NewStaticV4("AKFULL", "secret-full-key-1234567890", ""),
		Secure:       false,
		Region:       "us-east-1",
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		t.Fatalf("minio.New: %v", err)
	}
	minioPayload := []byte("hello from minio-go v7 independent SDK!")
	if _, err := mc.PutObject(ctx, "amp", "minio/test.txt", bytes.NewReader(minioPayload), int64(len(minioPayload)), minio.PutObjectOptions{ContentType: "text/plain"}); err != nil {
		t.Fatalf("minio PutObject: %v", err)
	}
	mo, err := mc.GetObject(ctx, "amp", "minio/test.txt", minio.GetObjectOptions{})
	if err != nil {
		t.Fatalf("minio GetObject: %v", err)
	}
	defer func() { _ = mo.Close() }()
	mb, err := io.ReadAll(mo)
	if err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("minio read: %v", err)
	}
	if !bytes.Equal(mb, minioPayload) {
		t.Fatalf("minio byte mismatch: got %q want %q", mb, minioPayload)
	}
}
