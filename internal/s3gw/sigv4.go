package s3gw

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	sigV4Algorithm          = "AWS4-HMAC-SHA256"
	unsignedPayload         = "UNSIGNED-PAYLOAD"
	streamingSignedPayload  = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD"
	streamingSignedTrailer  = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD-TRAILER"
	streamingUnsignedTrail  = "STREAMING-UNSIGNED-PAYLOAD-TRAILER"
	emptyPayloadSHA256      = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	defaultMaxClockSkew     = 15 * time.Minute
	maxPresignExpirySeconds = 7 * 24 * 3600
)

var (
	ErrMissingAuth     = errors.New("s3: missing authentication")
	ErrBadSignature    = errors.New("s3: signature does not match")
	ErrAccessKeyLookup = errors.New("s3: invalid access key id")
	ErrExpiredRequest  = errors.New("s3: request time skewed or presigned url expired")
	ErrMalformedAuth   = errors.New("s3: malformed authorization header or query")
)

// AuthResult carries the verified SigV4 context for a request.
type AuthResult struct {
	AccessKeyID string
	Region      string
	Service     string
	Date        string // YYYYMMDD
	AmzDate     time.Time
	Presigned   bool
	PayloadHash string
	SigningKey  []byte
	Signature   string
}

// CredentialLookup returns the secret access key for an accessKeyID (active, non-revoked).
type CredentialLookup func(accessKeyID string) (secretKey string, ok bool)

// VerifySigV4 verifies AWS Signature Version 4 for both header-signed and presigned requests.
func VerifySigV4(r *http.Request, now time.Time, lookup CredentialLookup) (*AuthResult, error) {
	if auth := r.Header.Get("Authorization"); auth != "" {
		return verifyHeaderSigV4(r, auth, now, lookup)
	}
	if r.URL.Query().Get("X-Amz-Algorithm") != "" {
		return verifyPresignedSigV4(r, now, lookup)
	}
	return nil, ErrMissingAuth
}

func verifyHeaderSigV4(r *http.Request, authHeader string, now time.Time, lookup CredentialLookup) (*AuthResult, error) {
	if !strings.HasPrefix(authHeader, sigV4Algorithm+" ") {
		return nil, ErrMalformedAuth
	}
	params := parseAuthParams(strings.TrimPrefix(authHeader, sigV4Algorithm+" "))
	cred := params["Credential"]
	signedHeadersStr := params["SignedHeaders"]
	gotSig := params["Signature"]
	if cred == "" || signedHeadersStr == "" || gotSig == "" {
		return nil, ErrMalformedAuth
	}
	credParts := strings.Split(cred, "/")
	if len(credParts) != 5 || credParts[4] != "aws4_request" || credParts[3] != "s3" {
		return nil, ErrMalformedAuth
	}
	accessKeyID, dateStr, region, service := credParts[0], credParts[1], credParts[2], credParts[3]

	amzDateStr := r.Header.Get("X-Amz-Date")
	if amzDateStr == "" {
		amzDateStr = r.Header.Get("Date")
	}
	amzTime, err := parseAmzDate(amzDateStr)
	if err != nil {
		return nil, ErrMalformedAuth
	}
	if dateStr != amzTime.UTC().Format("20060102") {
		return nil, ErrMalformedAuth
	}
	if diff := now.Sub(amzTime); diff > defaultMaxClockSkew || diff < -defaultMaxClockSkew {
		return nil, ErrExpiredRequest
	}

	secret, ok := lookup(accessKeyID)
	if !ok {
		return nil, ErrAccessKeyLookup
	}

	payloadHash := r.Header.Get("X-Amz-Content-Sha256")
	if payloadHash == "" {
		payloadHash = unsignedPayload
	}

	signedHeaders := strings.Split(signedHeadersStr, ";")
	hasHost := false
	for i, h := range signedHeaders {
		lh := strings.ToLower(strings.TrimSpace(h))
		signedHeaders[i] = lh
		if lh == "host" {
			hasHost = true
		}
	}
	if !hasHost {
		return nil, ErrMalformedAuth
	}
	sort.Strings(signedHeaders)
	canonicalReq := buildCanonicalRequest(r, r.URL.Query(), signedHeaders, payloadHash, false)
	scope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStr, region, service)
	sts := buildStringToSign(amzTime, scope, canonicalReq)
	signingKey := deriveSigningKey(secret, dateStr, region, service)
	wantSig := hex.EncodeToString(hmacSHA256(signingKey, []byte(sts)))

	if subtle.ConstantTimeCompare([]byte(strings.ToLower(gotSig)), []byte(wantSig)) != 1 {
		return nil, ErrBadSignature
	}

	return &AuthResult{
		AccessKeyID: accessKeyID,
		Region:      region,
		Service:     service,
		Date:        dateStr,
		AmzDate:     amzTime,
		Presigned:   false,
		PayloadHash: payloadHash,
		SigningKey:  signingKey,
		Signature:   wantSig,
	}, nil
}

func verifyPresignedSigV4(r *http.Request, now time.Time, lookup CredentialLookup) (*AuthResult, error) {
	q := r.URL.Query()
	if q.Get("X-Amz-Algorithm") != sigV4Algorithm {
		return nil, ErrMalformedAuth
	}
	cred := q.Get("X-Amz-Credential")
	signedHeadersStr := q.Get("X-Amz-SignedHeaders")
	gotSig := q.Get("X-Amz-Signature")
	amzDateStr := q.Get("X-Amz-Date")
	expiresStr := q.Get("X-Amz-Expires")
	if cred == "" || signedHeadersStr == "" || gotSig == "" || amzDateStr == "" || expiresStr == "" {
		return nil, ErrMalformedAuth
	}
	expiresSec, err := strconv.Atoi(expiresStr)
	if err != nil || expiresSec < 1 || expiresSec > maxPresignExpirySeconds {
		return nil, ErrMalformedAuth
	}
	amzTime, err := parseAmzDate(amzDateStr)
	if err != nil {
		return nil, ErrMalformedAuth
	}
	if now.After(amzTime.Add(time.Duration(expiresSec) * time.Second)) {
		return nil, ErrExpiredRequest
	}
	if amzTime.After(now.Add(defaultMaxClockSkew)) {
		return nil, ErrExpiredRequest
	}

	credParts := strings.Split(cred, "/")
	if len(credParts) != 5 || credParts[4] != "aws4_request" || credParts[3] != "s3" {
		return nil, ErrMalformedAuth
	}
	accessKeyID, dateStr, region, service := credParts[0], credParts[1], credParts[2], credParts[3]

	secret, ok := lookup(accessKeyID)
	if !ok {
		return nil, ErrAccessKeyLookup
	}

	payloadHash := q.Get("X-Amz-Content-Sha256")
	if payloadHash == "" {
		payloadHash = unsignedPayload
	}

	signedHeaders := strings.Split(signedHeadersStr, ";")
	sort.Strings(signedHeaders)
	canonicalReq := buildCanonicalRequest(r, q, signedHeaders, payloadHash, true)
	scope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStr, region, service)
	sts := buildStringToSign(amzTime, scope, canonicalReq)
	signingKey := deriveSigningKey(secret, dateStr, region, service)
	wantSig := hex.EncodeToString(hmacSHA256(signingKey, []byte(sts)))

	if subtle.ConstantTimeCompare([]byte(strings.ToLower(gotSig)), []byte(wantSig)) != 1 {
		return nil, ErrBadSignature
	}

	return &AuthResult{
		AccessKeyID: accessKeyID,
		Region:      region,
		Service:     service,
		Date:        dateStr,
		AmzDate:     amzTime,
		Presigned:   true,
		PayloadHash: payloadHash,
		SigningKey:  signingKey,
		Signature:   wantSig,
	}, nil
}

// WrapPayloadReader wraps r.Body to verify single-shot SHA-256 or decode/verify
// aws-chunked streaming payloads without buffering the whole object in RAM.
func WrapPayloadReader(body io.Reader, auth *AuthResult) (io.Reader, error) {
	if auth == nil {
		return body, nil
	}
	switch auth.PayloadHash {
	case unsignedPayload, "":
		return body, nil
	case streamingSignedPayload, streamingSignedTrailer:
		return newAWSChunkedReader(body, auth, true), nil
	case streamingUnsignedTrail:
		return newAWSChunkedReader(body, auth, false), nil
	default:
		// Hex-encoded SHA-256 digest of the entire payload.
		if len(auth.PayloadHash) == 64 {
			if auth.PayloadHash == emptyPayloadSHA256 {
				return &sha256VerifyReader{r: body, h: sha256.New(), want: auth.PayloadHash}, nil
			}
			return &sha256VerifyReader{r: body, h: sha256.New(), want: strings.ToLower(auth.PayloadHash)}, nil
		}
		return body, nil
	}
}

type sha256VerifyReader struct {
	r    io.Reader
	h    hashWriter
	want string
}

type hashWriter interface {
	io.Writer
	Sum([]byte) []byte
}

func (s *sha256VerifyReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		_, _ = s.h.Write(p[:n])
	}
	if err == io.EOF {
		got := hex.EncodeToString(s.h.Sum(nil))
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.want)) != 1 {
			return n, ErrBadSignature
		}
	}
	return n, err
}

// awsChunkedReader streams and verifies AWS V4 chunked payload framing.
type awsChunkedReader struct {
	br      *bufio.Reader
	auth    *AuthResult
	verify  bool
	prevSig string
	curLeft int64
	curBuf  bytes.Buffer
	done    bool
	err     error
}

func newAWSChunkedReader(r io.Reader, auth *AuthResult, verify bool) *awsChunkedReader {
	return &awsChunkedReader{
		br:      bufio.NewReaderSize(r, 64*1024),
		auth:    auth,
		verify:  verify,
		prevSig: auth.Signature,
	}
}

func (c *awsChunkedReader) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if c.curBuf.Len() > 0 {
		return c.curBuf.Read(p)
	}
	if c.done {
		return 0, io.EOF
	}
	line, err := readBoundedLine(c.br, 4096)
	if err != nil {
		c.err = err
		return 0, err
	}
	line = strings.TrimRight(line, "\r\n")
	sizeStr := line
	chunkSig := ""
	if idx := strings.IndexByte(line, ';'); idx >= 0 {
		sizeStr = line[:idx]
		rest := line[idx+1:]
		for _, kv := range strings.Split(rest, ";") {
			if strings.HasPrefix(kv, "chunk-signature=") {
				chunkSig = strings.TrimPrefix(kv, "chunk-signature=")
			}
		}
	}
	size, err := strconv.ParseInt(sizeStr, 16, 64)
	if err != nil || size < 0 {
		c.err = fmt.Errorf("s3: invalid aws-chunked size %q", sizeStr)
		return 0, c.err
	}

	// Fail closed if chunk verification is required and signature is missing.
	if c.verify && chunkSig == "" {
		c.err = ErrBadSignature
		return 0, c.err
	}

	// Guard against absurd chunk allocations (bounded memory on 1 GB RAM LXC).
	if size > 16*1024*1024 {
		c.err = errors.New("s3: chunk exceeds 16 MiB safety limit")
		return 0, c.err
	}

	data := make([]byte, size)
	if size > 0 {
		if _, err := io.ReadFull(c.br, data); err != nil {
			c.err = err
			return 0, err
		}
	}
	// Consume and validate trailing CRLF after chunk data.
	crlf := make([]byte, 2)
	if _, err := io.ReadFull(c.br, crlf); err != nil && err != io.EOF {
		c.err = err
		return 0, err
	} else if err == nil && (crlf[0] != '\r' || crlf[1] != '\n') {
		c.err = errors.New("s3: malformed aws-chunked CRLF framing")
		return 0, c.err
	}

	if c.verify {
		sum := sha256.Sum256(data)
		scope := fmt.Sprintf("%s/%s/%s/aws4_request", c.auth.Date, c.auth.Region, c.auth.Service)
		sts := strings.Join([]string{
			"AWS4-HMAC-SHA256-PAYLOAD",
			c.auth.AmzDate.UTC().Format("20060102T150405Z"),
			scope,
			c.prevSig,
			emptyPayloadSHA256,
			hex.EncodeToString(sum[:]),
		}, "\n")
		want := hex.EncodeToString(hmacSHA256(c.auth.SigningKey, []byte(sts)))
		if subtle.ConstantTimeCompare([]byte(strings.ToLower(chunkSig)), []byte(want)) != 1 {
			c.err = ErrBadSignature
			return 0, c.err
		}
		c.prevSig = want
	}

	if size == 0 {
		c.done = true
		return 0, io.EOF
	}
	c.curBuf.Write(data)
	return c.curBuf.Read(p)
}

func buildCanonicalRequest(r *http.Request, query url.Values, signedHeaders []string, payloadHash string, excludeSig bool) string {
	// Use EscapedPath to preserve exact encoded characters sent by SDKs.
	canonURI := r.URL.EscapedPath()
	if canonURI == "" {
		canonURI = "/"
	}

	keys := make([]string, 0, len(query))
	for k := range query {
		if excludeSig && strings.EqualFold(k, "X-Amz-Signature") {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var qParts []string
	for _, k := range keys {
		vals := append([]string(nil), query[k]...)
		sort.Strings(vals)
		ek := awsPercentEncode(k)
		for _, v := range vals {
			qParts = append(qParts, ek+"="+awsPercentEncode(v))
		}
	}
	canonQuery := strings.Join(qParts, "&")

	var canonHeaders strings.Builder
	var lowerSigned []string
	for _, h := range signedHeaders {
		lh := strings.ToLower(strings.TrimSpace(h))
		lowerSigned = append(lowerSigned, lh)
		var val string
		if lh == "host" {
			val = r.Host
		} else {
			vals := r.Header.Values(h)
			trimmed := make([]string, len(vals))
			for i, v := range vals {
				trimmed[i] = collapseSpaces(v)
			}
			val = strings.Join(trimmed, ",")
		}
		canonHeaders.WriteString(lh)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(val)
		canonHeaders.WriteByte('\n')
	}

	return strings.Join([]string{
		r.Method,
		canonURI,
		canonQuery,
		canonHeaders.String(),
		strings.Join(lowerSigned, ";"),
		payloadHash,
	}, "\n")
}

func buildStringToSign(amzTime time.Time, scope, canonicalRequest string) string {
	sum := sha256.Sum256([]byte(canonicalRequest))
	return strings.Join([]string{
		sigV4Algorithm,
		amzTime.UTC().Format("20060102T150405Z"),
		scope,
		hex.EncodeToString(sum[:]),
	}, "\n")
}

func deriveSigningKey(secret, dateStr, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), []byte(dateStr))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(service))
	return hmacSHA256(kService, []byte("aws4_request"))
}

func hmacSHA256(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}

func parseAuthParams(s string) map[string]string {
	out := make(map[string]string)
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		kv := strings.SplitN(part, "=", 2)
		if len(kv) == 2 {
			out[strings.TrimSpace(kv[0])] = strings.TrimSpace(kv[1])
		}
	}
	return out
}

func parseAmzDate(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, ErrMalformedAuth
	}
	if t, err := time.Parse("20060102T150405Z", s); err == nil {
		return t, nil
	}
	if t, err := http.ParseTime(s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, ErrMalformedAuth
}

func collapseSpaces(s string) string {
	s = strings.TrimSpace(s)
	return strings.Join(strings.Fields(s), " ")
}

func readBoundedLine(br *bufio.Reader, maxLen int) (string, error) {
	var buf []byte
	for len(buf) < maxLen {
		frag, isPrefix, err := br.ReadLine()
		buf = append(buf, frag...)
		if err != nil {
			return "", err
		}
		if !isPrefix {
			return string(buf), nil
		}
	}
	return "", errors.New("s3: aws-chunked header line exceeds limit")
}

func awsPercentEncode(s string) string {
	const hexChars = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexChars[c>>4])
			b.WriteByte(hexChars[c&0x0f])
		}
	}
	return b.String()
}
