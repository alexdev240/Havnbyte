package s3gw

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/types"
)

// Grant represents the permissions an authenticated access key holds on a bucket.
type Grant struct {
	CanRead   bool // covers ListBucket, HeadBucket, HeadObject, GetObject, ListParts, ListMultipartUploads
	CanWrite  bool // covers PutObject, CreateMultipartUpload, UploadPart, CompleteMultipartUpload, AbortMultipartUpload
	CanDelete bool // covers DeleteObject, DeleteObjects
}

// BucketInfo is returned by ListBuckets/HeadBucket.
type BucketInfo struct {
	Name      string
	Region    string
	CreatedAt time.Time
}

// ObjectMeta describes a stored object for HEAD/GET/LIST responses.
type ObjectMeta struct {
	Key          string
	Size         int64
	ETag         string
	SHA256Hex    string
	ContentType  string
	LastModified time.Time
	Metadata     map[string]string
	State        types.GenerationState
	MissingState string
}

// ListInput holds S3 ListObjects/ListObjectsV2 query parameters.
type ListInput struct {
	Bucket            string
	Prefix            string
	Delimiter         string
	Marker            string
	ContinuationToken string
	MaxKeys           int
}

// ListOutput holds a page of listed objects and common prefixes.
type ListOutput struct {
	Objects        []ObjectMeta
	CommonPrefixes []string
	IsTruncated    bool
	NextToken      string
	NextMarker     string
}

// PutInput carries metadata and body stream for PutObject.
type PutInput struct {
	Bucket      string
	Key         string
	ContentType string
	ContentLen  int64 // -1 if unknown
	Metadata    map[string]string
	Body        io.Reader
}

// MultipartPart describes a staged multipart part.
type MultipartPart struct {
	PartNumber   int
	Size         int64
	ETag         string
	LastModified time.Time
}

// MultipartUploadInfo describes an active multipart upload.
type MultipartUploadInfo struct {
	UploadID  string
	Key       string
	Initiated time.Time
}

// CompletePart identifies an ordered part in CompleteMultipartUpload.
type CompletePart struct {
	PartNumber int
	ETag       string
}

// Backend is the storage and authorization interface used by the S3 HTTP server.
type Backend interface {
	LookupCredential(ctx context.Context, accessKeyID string) (keyID string, secret string, ok bool)
	TouchCredential(ctx context.Context, keyID string)
	CheckGrant(ctx context.Context, keyID, bucket string) (Grant, bool, error)

	ListBuckets(ctx context.Context, keyID string) ([]BucketInfo, error)
	HeadBucket(ctx context.Context, bucket string) (*BucketInfo, error)

	PutObject(ctx context.Context, in PutInput) (*ObjectMeta, error)
	HeadObject(ctx context.Context, bucket, key string) (*ObjectMeta, error)
	GetObject(ctx context.Context, bucket, key string, rangeStart, rangeEnd int64) (io.ReadCloser, *ObjectMeta, int64, int64, error)
	ListObjects(ctx context.Context, in ListInput) (*ListOutput, error)
	DeleteObject(ctx context.Context, bucket, key string) error

	CreateMultipartUpload(ctx context.Context, bucket, key, contentType string, metadata map[string]string) (string, error)
	UploadPart(ctx context.Context, bucket, key, uploadID string, partNumber int, contentLen int64, body io.Reader) (*MultipartPart, error)
	ListParts(ctx context.Context, bucket, key, uploadID string, marker, maxParts int) ([]MultipartPart, bool, int, error)
	ListMultipartUploads(ctx context.Context, bucket, prefix string, maxUploads int) ([]MultipartUploadInfo, bool, error)
	CompleteMultipartUpload(ctx context.Context, bucket, key, uploadID string, parts []CompletePart) (*ObjectMeta, error)
	AbortMultipartUpload(ctx context.Context, bucket, key, uploadID string) error
}

// Server serves the S3 REST API over net/http with strict SigV4 auth and zero admin routes.
type Server struct {
	backend    Backend
	baseDomain string // optional virtual-hosted-style base domain (e.g. "s3.home.example.com")
	region     string
	nowFn      func() time.Time
}

// Options configures the S3 server.
type Options struct {
	BaseDomain string
	Region     string
	NowFn      func() time.Time
}

// NewServer constructs an S3 HTTP handler.
func NewServer(backend Backend, opts Options) *Server {
	region := opts.Region
	if region == "" {
		region = "us-east-1"
	}
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Server{
		backend:    backend,
		baseDomain: strings.ToLower(strings.TrimPrefix(opts.BaseDomain, ".")),
		region:     region,
		nowFn:      nowFn,
	}
}

// ServeHTTP dispatches authenticated S3 requests.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reqID, _ := crypto.RandomHex(8)
	ctx := r.Context()

	var resolvedKeyID string
	auth, err := VerifySigV4(r, s.nowFn(), func(accessKeyID string) (string, bool) {
		keyID, secret, ok := s.backend.LookupCredential(ctx, accessKeyID)
		if ok {
			resolvedKeyID = keyID
		}
		return secret, ok
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrMissingAuth):
			writeXMLError(w, http.StatusForbidden, "AccessDenied", "Authentication required.", r.URL.Path, reqID)
		case errors.Is(err, ErrExpiredRequest):
			writeXMLError(w, http.StatusForbidden, "RequestTimeTooSkewed", "The request signature or timestamp has expired.", r.URL.Path, reqID)
		case errors.Is(err, ErrAccessKeyLookup):
			writeXMLError(w, http.StatusForbidden, "InvalidAccessKeyId", "The access key ID does not exist.", r.URL.Path, reqID)
		default:
			writeXMLError(w, http.StatusForbidden, "SignatureDoesNotMatch", "The request signature does not match.", r.URL.Path, reqID)
		}
		return
	}

	if resolvedKeyID != "" {
		s.backend.TouchCredential(ctx, resolvedKeyID)
	}

	bucket, key := s.extractBucketKey(r)
	q := r.URL.Query()

	// Root service request: ListBuckets.
	if bucket == "" {
		if r.Method == http.MethodGet {
			s.handleListBuckets(w, r, resolvedKeyID, reqID)
			return
		}
		writeXMLError(w, http.StatusNotImplemented, "NotImplemented", "Operation is not supported.", r.URL.Path, reqID)
		return
	}

	// Enforce per-bucket grant existence before executing bucket or object operations.
	grant, exists, err := s.backend.CheckGrant(ctx, resolvedKeyID, bucket)
	if err != nil {
		s.writeBackendError(w, err, r.URL.Path, reqID)
		return
	}
	if !exists {
		writeXMLError(w, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist.", bucket, reqID)
		return
	}

	// Bucket-level operations (no object key).
	if key == "" {
		switch {
		case r.Method == http.MethodHead:
			if !grant.CanRead && !grant.CanWrite && !grant.CanDelete {
				writeXMLError(w, http.StatusForbidden, "AccessDenied", "Access Denied", bucket, reqID)
				return
			}
			s.handleHeadBucket(w, r, bucket, reqID)
		case r.Method == http.MethodGet && q.Has("location"):
			if !grant.CanRead && !grant.CanWrite && !grant.CanDelete {
				writeXMLError(w, http.StatusForbidden, "AccessDenied", "Access Denied", bucket, reqID)
				return
			}
			s.handleGetBucketLocation(w, r, bucket, reqID)
		case r.Method == http.MethodGet && q.Has("uploads"):
			if !grant.CanRead && !grant.CanWrite {
				writeXMLError(w, http.StatusForbidden, "AccessDenied", "Access Denied", bucket, reqID)
				return
			}
			s.handleListMultipartUploads(w, r, bucket, reqID)
		case r.Method == http.MethodGet && (q.Has("versioning") || q.Has("lifecycle") || q.Has("policy") || q.Has("cors") || q.Has("acl") || q.Has("tagging")):
			writeXMLError(w, http.StatusNotImplemented, "NotImplemented", "This bucket subresource is not supported by Havnbyte.", bucket, reqID)
		case r.Method == http.MethodGet:
			if !grant.CanRead {
				writeXMLError(w, http.StatusForbidden, "AccessDenied", "ListBucket permission required.", bucket, reqID)
				return
			}
			s.handleListObjects(w, r, bucket, reqID)
		case r.Method == http.MethodPost && q.Has("delete"):
			if !grant.CanDelete {
				writeXMLError(w, http.StatusForbidden, "AccessDenied", "DeleteObject permission required.", bucket, reqID)
				return
			}
			s.handleDeleteObjects(w, r, bucket, auth, reqID)
		case r.Method == http.MethodPut:
			writeXMLError(w, http.StatusForbidden, "AccessDenied", "Buckets are managed in the Havnbyte web dashboard.", bucket, reqID)
		case r.Method == http.MethodDelete:
			writeXMLError(w, http.StatusForbidden, "AccessDenied", "Buckets are managed in the Havnbyte web dashboard.", bucket, reqID)
		default:
			writeXMLError(w, http.StatusNotImplemented, "NotImplemented", "Operation is not supported.", bucket, reqID)
		}
		return
	}

	// Object-level operations.
	switch r.Method {
	case http.MethodPost:
		if q.Has("uploads") {
			if !grant.CanWrite {
				writeXMLError(w, http.StatusForbidden, "AccessDenied", "Write permission required.", key, reqID)
				return
			}
			s.handleCreateMultipartUpload(w, r, bucket, key, reqID)
			return
		}
		if q.Get("uploadId") != "" {
			if !grant.CanWrite {
				writeXMLError(w, http.StatusForbidden, "AccessDenied", "Write permission required.", key, reqID)
				return
			}
			s.handleCompleteMultipartUpload(w, r, bucket, key, q.Get("uploadId"), auth, reqID)
			return
		}
		writeXMLError(w, http.StatusNotImplemented, "NotImplemented", "Operation is not supported.", key, reqID)
	case http.MethodPut:
		if r.Header.Get("x-amz-copy-source") != "" {
			writeXMLError(w, http.StatusNotImplemented, "NotImplemented", "Server-side CopyObject is not supported by Havnbyte.", key, reqID)
			return
		}
		if !grant.CanWrite {
			writeXMLError(w, http.StatusForbidden, "AccessDenied", "Write permission required.", key, reqID)
			return
		}
		if q.Get("uploadId") != "" && q.Get("partNumber") != "" {
			s.handleUploadPart(w, r, bucket, key, q.Get("uploadId"), q.Get("partNumber"), auth, reqID)
			return
		}
		s.handlePutObject(w, r, bucket, key, auth, reqID)
	case http.MethodHead:
		if !grant.CanRead {
			writeXMLError(w, http.StatusForbidden, "AccessDenied", "Read permission required.", key, reqID)
			return
		}
		s.handleHeadObject(w, r, bucket, key, reqID)
	case http.MethodGet:
		if q.Get("uploadId") != "" {
			if !grant.CanRead && !grant.CanWrite {
				writeXMLError(w, http.StatusForbidden, "AccessDenied", "Access Denied", key, reqID)
				return
			}
			s.handleListParts(w, r, bucket, key, q.Get("uploadId"), reqID)
			return
		}
		if !grant.CanRead {
			writeXMLError(w, http.StatusForbidden, "AccessDenied", "Read permission required.", key, reqID)
			return
		}
		s.handleGetObject(w, r, bucket, key, reqID)
	case http.MethodDelete:
		if q.Get("uploadId") != "" {
			if !grant.CanWrite && !grant.CanDelete {
				writeXMLError(w, http.StatusForbidden, "AccessDenied", "Write or Delete permission required.", key, reqID)
				return
			}
			s.handleAbortMultipartUpload(w, r, bucket, key, q.Get("uploadId"), reqID)
			return
		}
		if !grant.CanDelete {
			writeXMLError(w, http.StatusForbidden, "AccessDenied", "Delete permission required.", key, reqID)
			return
		}
		s.handleDeleteObject(w, r, bucket, key, reqID)
	default:
		writeXMLError(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "The specified method is not allowed.", key, reqID)
	}
}

func (s *Server) extractBucketKey(r *http.Request) (bucket, key string) {
	// Optional virtual-hosted-style routing: <bucket>.<baseDomain>/<key>
	if s.baseDomain != "" {
		host := strings.ToLower(r.Host)
		if colon := strings.LastIndexByte(host, ':'); colon >= 0 && !strings.HasPrefix(host, "[") {
			host = host[:colon]
		}
		suffix := "." + s.baseDomain
		if strings.HasSuffix(host, suffix) {
			candidate := strings.TrimSuffix(host, suffix)
			if candidate != "" && !strings.Contains(candidate, ".") {
				rawKey := strings.TrimPrefix(r.URL.EscapedPath(), "/")
				decoded, err := url.PathUnescape(rawKey)
				if err != nil {
					decoded = strings.TrimPrefix(r.URL.Path, "/")
				}
				return candidate, decoded
			}
		}
	}

	// Default path-style routing: /<bucket>/<key>
	escaped := strings.TrimPrefix(r.URL.EscapedPath(), "/")
	if escaped == "" {
		return "", ""
	}
	slash := strings.IndexByte(escaped, '/')
	if slash < 0 {
		b, err := url.PathUnescape(escaped)
		if err != nil {
			b = escaped
		}
		return b, ""
	}
	bEsc := escaped[:slash]
	kEsc := escaped[slash+1:]
	b, err := url.PathUnescape(bEsc)
	if err != nil {
		b = bEsc
	}
	k, err := url.PathUnescape(kEsc)
	if err != nil {
		k = kEsc
	}
	return b, k
}

func (s *Server) handleListBuckets(w http.ResponseWriter, r *http.Request, keyID, reqID string) {
	buckets, err := s.backend.ListBuckets(r.Context(), keyID)
	if err != nil {
		s.writeBackendError(w, err, "/", reqID)
		return
	}
	out := listAllMyBucketsResult{
		Xmlns: s3XMLNS,
		Owner: xmlOwner{ID: "havnbyte", DisplayName: "havnbyte"},
	}
	for _, b := range buckets {
		out.Buckets.Bucket = append(out.Buckets.Bucket, xmlBucket{
			Name:         b.Name,
			CreationDate: formatS3Time(b.CreatedAt),
		})
	}
	writeXML(w, http.StatusOK, reqID, out)
}

func (s *Server) handleHeadBucket(w http.ResponseWriter, r *http.Request, bucket, reqID string) {
	info, err := s.backend.HeadBucket(r.Context(), bucket)
	if err != nil {
		s.writeBackendError(w, err, bucket, reqID)
		return
	}
	region := info.Region
	if region == "" {
		region = s.region
	}
	w.Header().Set("x-amz-bucket-region", region)
	w.Header().Set("x-amz-request-id", reqID)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleGetBucketLocation(w http.ResponseWriter, r *http.Request, bucket, reqID string) {
	info, err := s.backend.HeadBucket(r.Context(), bucket)
	if err != nil {
		s.writeBackendError(w, err, bucket, reqID)
		return
	}
	val := info.Region
	if val == "us-east-1" {
		val = "" // S3 returns empty LocationConstraint for us-east-1.
	}
	writeXML(w, http.StatusOK, reqID, locationConstraint{Xmlns: s3XMLNS, Value: val})
}

func (s *Server) handleListObjects(w http.ResponseWriter, r *http.Request, bucket, reqID string) {
	q := r.URL.Query()
	maxKeys := 1000
	if mk := q.Get("max-keys"); mk != "" {
		if v, err := strconv.Atoi(mk); err == nil && v >= 0 && v <= 1000 {
			maxKeys = v
		}
	}
	isV2 := q.Get("list-type") == "2"
	in := ListInput{
		Bucket:            bucket,
		Prefix:            q.Get("prefix"),
		Delimiter:         q.Get("delimiter"),
		Marker:            q.Get("marker"),
		ContinuationToken: q.Get("continuation-token"),
		MaxKeys:           maxKeys,
	}
	res, err := s.backend.ListObjects(r.Context(), in)
	if err != nil {
		s.writeBackendError(w, err, bucket, reqID)
		return
	}
	if isV2 {
		out := listBucketV2Result{
			Xmlns:                 s3XMLNS,
			Name:                  bucket,
			Prefix:                in.Prefix,
			KeyCount:              len(res.Objects) + len(res.CommonPrefixes),
			MaxKeys:               maxKeys,
			Delimiter:             in.Delimiter,
			IsTruncated:           res.IsTruncated,
			ContinuationToken:     in.ContinuationToken,
			NextContinuationToken: res.NextToken,
		}
		for _, o := range res.Objects {
			out.Contents = append(out.Contents, xmlObject{
				Key:          o.Key,
				LastModified: formatS3Time(o.LastModified),
				ETag:         quoteETag(o.ETag),
				Size:         o.Size,
				StorageClass: "STANDARD",
			})
		}
		for _, p := range res.CommonPrefixes {
			out.CommonPrefixes = append(out.CommonPrefixes, xmlCommonPrefix{Prefix: p})
		}
		writeXML(w, http.StatusOK, reqID, out)
		return
	}
	out := listBucketV1Result{
		Xmlns:       s3XMLNS,
		Name:        bucket,
		Prefix:      in.Prefix,
		Marker:      in.Marker,
		NextMarker:  res.NextMarker,
		MaxKeys:     maxKeys,
		Delimiter:   in.Delimiter,
		IsTruncated: res.IsTruncated,
	}
	for _, o := range res.Objects {
		out.Contents = append(out.Contents, xmlObject{
			Key:          o.Key,
			LastModified: formatS3Time(o.LastModified),
			ETag:         quoteETag(o.ETag),
			Size:         o.Size,
			StorageClass: "STANDARD",
		})
	}
	for _, p := range res.CommonPrefixes {
		out.CommonPrefixes = append(out.CommonPrefixes, xmlCommonPrefix{Prefix: p})
	}
	writeXML(w, http.StatusOK, reqID, out)
}

func (s *Server) handlePutObject(w http.ResponseWriter, r *http.Request, bucket, key string, auth *AuthResult, reqID string) {
	body, err := WrapPayloadReader(r.Body, auth)
	if err != nil {
		writeXMLError(w, http.StatusBadRequest, "InvalidRequest", err.Error(), key, reqID)
		return
	}
	contentLen := r.ContentLength
	if decodedLen := r.Header.Get("X-Amz-Decoded-Content-Length"); decodedLen != "" {
		if v, err := strconv.ParseInt(decodedLen, 10, 64); err == nil && v >= 0 {
			contentLen = v
		}
	}
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/octet-stream"
	}
	meta, err := s.backend.PutObject(r.Context(), PutInput{
		Bucket:      bucket,
		Key:         key,
		ContentType: ct,
		ContentLen:  contentLen,
		Metadata:    extractUserMetadata(r.Header),
		Body:        body,
	})
	if err != nil {
		s.writeBackendError(w, err, key, reqID)
		return
	}
	w.Header().Set("ETag", quoteETag(meta.ETag))
	w.Header().Set("x-amz-request-id", reqID)
	if meta.State == types.GenLocalOnly {
		w.Header().Set("x-havnbyte-durability", "local-only")
	} else {
		w.Header().Set("x-havnbyte-durability", "verified")
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleHeadObject(w http.ResponseWriter, r *http.Request, bucket, key, reqID string) {
	meta, err := s.backend.HeadObject(r.Context(), bucket, key)
	if err != nil {
		s.writeBackendError(w, err, key, reqID)
		return
	}
	if status := checkConditionals(r, meta); status != 0 {
		w.Header().Set("x-amz-request-id", reqID)
		w.WriteHeader(status)
		return
	}
	writeObjectHeaders(w, meta, reqID)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleGetObject(w http.ResponseWriter, r *http.Request, bucket, key, reqID string) {
	rangeStart, rangeEnd := int64(-1), int64(-1)
	if rh := r.Header.Get("Range"); rh != "" {
		var ok bool
		rangeStart, rangeEnd, ok = parseByteRange(rh)
		if !ok {
			writeXMLError(w, http.StatusRequestedRangeNotSatisfiable, "InvalidRange", "The requested range is not satisfiable.", key, reqID)
			return
		}
	}
	rc, meta, start, end, err := s.backend.GetObject(r.Context(), bucket, key, rangeStart, rangeEnd)
	if err != nil {
		s.writeBackendError(w, err, key, reqID)
		return
	}
	defer func() { _ = rc.Close() }()

	if status := checkConditionals(r, meta); status != 0 {
		w.Header().Set("x-amz-request-id", reqID)
		w.WriteHeader(status)
		return
	}

	writeObjectHeaders(w, meta, reqID)
	if rangeStart >= 0 || rangeEnd >= 0 {
		partLen := end - start + 1
		if meta.Size == 0 {
			partLen = 0
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, meta.Size))
		w.Header().Set("Content-Length", strconv.FormatInt(partLen, 10))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.Header().Set("Content-Length", strconv.FormatInt(meta.Size, 10))
		w.WriteHeader(http.StatusOK)
	}
	_, _ = io.CopyBuffer(w, rc, make([]byte, 256*1024))
}

func (s *Server) handleDeleteObject(w http.ResponseWriter, r *http.Request, bucket, key, reqID string) {
	if err := s.backend.DeleteObject(r.Context(), bucket, key); err != nil {
		if !errors.Is(err, types.ErrNotFound) {
			s.writeBackendError(w, err, key, reqID)
			return
		}
	}
	w.Header().Set("x-amz-request-id", reqID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteObjects(w http.ResponseWriter, r *http.Request, bucket string, auth *AuthResult, reqID string) {
	body, err := WrapPayloadReader(r.Body, auth)
	if err != nil {
		writeXMLError(w, http.StatusBadRequest, "MalformedXML", err.Error(), bucket, reqID)
		return
	}
	var req deleteObjectsRequest
	if err := xml.NewDecoder(io.LimitReader(body, 4*1024*1024)).Decode(&req); err != nil {
		writeXMLError(w, http.StatusBadRequest, "MalformedXML", "Invalid Delete XML body.", bucket, reqID)
		return
	}
	out := deleteObjectsResult{Xmlns: s3XMLNS}
	for _, item := range req.Objects {
		if err := s.backend.DeleteObject(r.Context(), bucket, item.Key); err != nil && !errors.Is(err, types.ErrNotFound) {
			out.Errors = append(out.Errors, xmlDeleteError{
				Key:     item.Key,
				Code:    "InternalError",
				Message: err.Error(),
			})
			continue
		}
		if !req.Quiet {
			out.Deleted = append(out.Deleted, xmlDeletedItem{Key: item.Key})
		}
	}
	writeXML(w, http.StatusOK, reqID, out)
}

func (s *Server) handleCreateMultipartUpload(w http.ResponseWriter, r *http.Request, bucket, key, reqID string) {
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/octet-stream"
	}
	uploadID, err := s.backend.CreateMultipartUpload(r.Context(), bucket, key, ct, extractUserMetadata(r.Header))
	if err != nil {
		s.writeBackendError(w, err, key, reqID)
		return
	}
	writeXML(w, http.StatusOK, reqID, initiateMultipartUploadResult{
		Xmlns:    s3XMLNS,
		Bucket:   bucket,
		Key:      key,
		UploadID: uploadID,
	})
}

func (s *Server) handleUploadPart(w http.ResponseWriter, r *http.Request, bucket, key, uploadID, partNumStr string, auth *AuthResult, reqID string) {
	partNum, err := strconv.Atoi(partNumStr)
	if err != nil || partNum < 1 || partNum > 10000 {
		writeXMLError(w, http.StatusBadRequest, "InvalidArgument", "Part number must be between 1 and 10000.", key, reqID)
		return
	}
	body, err := WrapPayloadReader(r.Body, auth)
	if err != nil {
		writeXMLError(w, http.StatusBadRequest, "InvalidRequest", err.Error(), key, reqID)
		return
	}
	contentLen := r.ContentLength
	if decodedLen := r.Header.Get("X-Amz-Decoded-Content-Length"); decodedLen != "" {
		if v, err := strconv.ParseInt(decodedLen, 10, 64); err == nil && v >= 0 {
			contentLen = v
		}
	}
	part, err := s.backend.UploadPart(r.Context(), bucket, key, uploadID, partNum, contentLen, body)
	if err != nil {
		s.writeBackendError(w, err, key, reqID)
		return
	}
	w.Header().Set("ETag", quoteETag(part.ETag))
	w.Header().Set("x-amz-request-id", reqID)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleListParts(w http.ResponseWriter, r *http.Request, bucket, key, uploadID, reqID string) {
	q := r.URL.Query()
	marker, _ := strconv.Atoi(q.Get("part-number-marker"))
	maxParts := 1000
	if mp := q.Get("max-parts"); mp != "" {
		if v, err := strconv.Atoi(mp); err == nil && v > 0 && v <= 1000 {
			maxParts = v
		}
	}
	parts, truncated, nextMarker, err := s.backend.ListParts(r.Context(), bucket, key, uploadID, marker, maxParts)
	if err != nil {
		s.writeBackendError(w, err, key, reqID)
		return
	}
	out := listPartsResult{
		Xmlns:                s3XMLNS,
		Bucket:               bucket,
		Key:                  key,
		UploadID:             uploadID,
		PartNumberMarker:     marker,
		NextPartNumberMarker: nextMarker,
		MaxParts:             maxParts,
		IsTruncated:          truncated,
	}
	for _, p := range parts {
		out.Parts = append(out.Parts, xmlPart{
			PartNumber:   p.PartNumber,
			LastModified: formatS3Time(p.LastModified),
			ETag:         quoteETag(p.ETag),
			Size:         p.Size,
		})
	}
	writeXML(w, http.StatusOK, reqID, out)
}

func (s *Server) handleListMultipartUploads(w http.ResponseWriter, r *http.Request, bucket, reqID string) {
	q := r.URL.Query()
	maxUploads := 1000
	if mu := q.Get("max-uploads"); mu != "" {
		if v, err := strconv.Atoi(mu); err == nil && v > 0 && v <= 1000 {
			maxUploads = v
		}
	}
	uploads, truncated, err := s.backend.ListMultipartUploads(r.Context(), bucket, q.Get("prefix"), maxUploads)
	if err != nil {
		s.writeBackendError(w, err, bucket, reqID)
		return
	}
	out := listMultipartUploadsResult{
		Xmlns:       s3XMLNS,
		Bucket:      bucket,
		Prefix:      q.Get("prefix"),
		MaxUploads:  maxUploads,
		IsTruncated: truncated,
	}
	for _, u := range uploads {
		out.Uploads = append(out.Uploads, xmlMultipartItem{
			Key:       u.Key,
			UploadID:  u.UploadID,
			Initiated: formatS3Time(u.Initiated),
		})
	}
	writeXML(w, http.StatusOK, reqID, out)
}

func (s *Server) handleCompleteMultipartUpload(w http.ResponseWriter, r *http.Request, bucket, key, uploadID string, auth *AuthResult, reqID string) {
	body, err := WrapPayloadReader(r.Body, auth)
	if err != nil {
		writeXMLError(w, http.StatusBadRequest, "MalformedXML", err.Error(), key, reqID)
		return
	}
	var req completeMultipartUploadRequest
	if err := xml.NewDecoder(io.LimitReader(body, 4*1024*1024)).Decode(&req); err != nil {
		writeXMLError(w, http.StatusBadRequest, "MalformedXML", "Invalid CompleteMultipartUpload XML.", key, reqID)
		return
	}
	parts := make([]CompletePart, len(req.Parts))
	for i, p := range req.Parts {
		parts[i] = CompletePart{PartNumber: p.PartNumber, ETag: strings.Trim(p.ETag, `"`)}
	}
	meta, err := s.backend.CompleteMultipartUpload(r.Context(), bucket, key, uploadID, parts)
	if err != nil {
		s.writeBackendError(w, err, key, reqID)
		return
	}
	writeXML(w, http.StatusOK, reqID, completeMultipartUploadResult{
		Xmlns:    s3XMLNS,
		Location: "/" + bucket + "/" + key,
		Bucket:   bucket,
		Key:      key,
		ETag:     quoteETag(meta.ETag),
	})
}

func (s *Server) handleAbortMultipartUpload(w http.ResponseWriter, r *http.Request, bucket, key, uploadID, reqID string) {
	if err := s.backend.AbortMultipartUpload(r.Context(), bucket, key, uploadID); err != nil {
		s.writeBackendError(w, err, key, reqID)
		return
	}
	w.Header().Set("x-amz-request-id", reqID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) writeBackendError(w http.ResponseWriter, err error, resource, reqID string) {
	switch {
	case errors.Is(err, types.ErrNotFound):
		if strings.Contains(err.Error(), "upload") {
			writeXMLError(w, http.StatusNotFound, "NoSuchUpload", "The specified multipart upload does not exist.", resource, reqID)
		} else {
			writeXMLError(w, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.", resource, reqID)
		}
	case errors.Is(err, types.ErrAccessDenied):
		writeXMLError(w, http.StatusForbidden, "AccessDenied", "Access Denied", resource, reqID)
	case errors.Is(err, types.ErrInsufficientDisk), errors.Is(err, types.ErrQuotaExceeded):
		writeXMLError(w, http.StatusInsufficientStorage, "InsufficientStorage", err.Error(), resource, reqID)
	case errors.Is(err, types.ErrDriveRateLimit):
		writeXMLError(w, http.StatusServiceUnavailable, "SlowDown", "Google Drive rate limit reached; retry shortly.", resource, reqID)
	case errors.Is(err, types.ErrDriveQuota):
		writeXMLError(w, http.StatusInsufficientStorage, "QuotaExceeded", "Google Drive storage quota exceeded.", resource, reqID)
	case errors.Is(err, types.ErrDriveAuth), errors.Is(err, types.ErrDriveUnavailable), errors.Is(err, types.ErrCacheUnavailable), errors.Is(err, types.ErrClientTimeout):
		writeXMLError(w, http.StatusServiceUnavailable, "ServiceUnavailable", err.Error(), resource, reqID)
	case errors.Is(err, types.ErrConflict):
		writeXMLError(w, http.StatusConflict, "OperationAborted", err.Error(), resource, reqID)
	case errors.Is(err, ErrBadSignature):
		writeXMLError(w, http.StatusForbidden, "SignatureDoesNotMatch", "Payload signature mismatch.", resource, reqID)
	case errors.Is(err, types.ErrChecksumMismatch):
		writeXMLError(w, http.StatusBadRequest, "BadDigest", err.Error(), resource, reqID)
	case errors.Is(err, types.ErrInvalidInput):
		if strings.Contains(err.Error(), "range") {
			writeXMLError(w, http.StatusRequestedRangeNotSatisfiable, "InvalidRange", err.Error(), resource, reqID)
		} else if strings.Contains(err.Error(), "part") {
			writeXMLError(w, http.StatusBadRequest, "InvalidPart", err.Error(), resource, reqID)
		} else {
			writeXMLError(w, http.StatusBadRequest, "InvalidArgument", err.Error(), resource, reqID)
		}
	case errors.Is(err, types.ErrUnsupported):
		writeXMLError(w, http.StatusNotImplemented, "NotImplemented", err.Error(), resource, reqID)
	default:
		writeXMLError(w, http.StatusInternalServerError, "InternalError", "An internal error occurred.", resource, reqID)
	}
}

func writeObjectHeaders(w http.ResponseWriter, meta *ObjectMeta, reqID string) {
	w.Header().Set("ETag", quoteETag(meta.ETag))
	w.Header().Set("Content-Type", meta.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(meta.Size, 10))
	w.Header().Set("Last-Modified", meta.LastModified.UTC().Format(http.TimeFormat))
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("x-amz-request-id", reqID)
	if meta.State == types.GenLocalOnly {
		w.Header().Set("x-havnbyte-durability", "local-only")
	} else {
		w.Header().Set("x-havnbyte-durability", "verified")
	}
	for k, v := range meta.Metadata {
		w.Header().Set("x-amz-meta-"+k, v)
	}
}

func extractUserMetadata(h http.Header) map[string]string {
	out := make(map[string]string)
	for k, vals := range h {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-amz-meta-") && len(vals) > 0 {
			out[strings.TrimPrefix(lk, "x-amz-meta-")] = vals[0]
		}
	}
	return out
}

func parseByteRange(hdr string) (start, end int64, ok bool) {
	if !strings.HasPrefix(hdr, "bytes=") {
		return 0, 0, false
	}
	spec := strings.TrimPrefix(hdr, "bytes=")
	if strings.Contains(spec, ",") {
		return 0, 0, false // multi-range not supported by S3
	}
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	start, end = -1, -1
	if parts[0] != "" {
		v, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || v < 0 {
			return 0, 0, false
		}
		start = v
	}
	if parts[1] != "" {
		v, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || v < 0 {
			return 0, 0, false
		}
		end = v
	}
	if start == -1 && end == -1 {
		return 0, 0, false
	}
	if start >= 0 && end >= 0 && end < start {
		return 0, 0, false
	}
	return start, end, true
}

func checkConditionals(r *http.Request, meta *ObjectMeta) int {
	etag := quoteETag(meta.ETag)
	if im := r.Header.Get("If-Match"); im != "" && im != "*" {
		if quoteETag(strings.TrimSpace(im)) != etag {
			return http.StatusPreconditionFailed
		}
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" {
		if inm == "*" || quoteETag(strings.TrimSpace(inm)) == etag {
			return http.StatusNotModified
		}
	}
	if ims := r.Header.Get("If-Modified-Since"); ims != "" {
		if t, err := http.ParseTime(ims); err == nil {
			if !meta.LastModified.Truncate(time.Second).After(t) {
				return http.StatusNotModified
			}
		}
	}
	if ius := r.Header.Get("If-Unmodified-Since"); ius != "" {
		if t, err := http.ParseTime(ius); err == nil {
			if meta.LastModified.Truncate(time.Second).After(t) {
				return http.StatusPreconditionFailed
			}
		}
	}
	return 0
}
