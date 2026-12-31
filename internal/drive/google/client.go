package google

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/alexdev240/havnbyte/internal/drive"
	"github.com/alexdev240/havnbyte/internal/types"
)

const (
	// DefaultBaseURL is the official Google Drive API v3 origin.
	DefaultBaseURL = "https://www.googleapis.com"
	fileFields     = "id,name,mimeType,parents,size,sha256Checksum,md5Checksum,trashed,modifiedTime,appProperties"
)

// TokenProvider returns a valid OAuth2 access token (refreshing when needed).
type TokenProvider func(ctx context.Context) (string, error)

// Client implements drive.Adapter against the Google Drive API v3 REST/resumable wire protocol.
type Client struct {
	baseURL       string
	httpClient    *http.Client
	streamClient  *http.Client // For file contents: no total time limit, see stallGuard.
	stallTimeout  time.Duration
	tokenProvider TokenProvider
}

// Options configures a Google Drive API v3 client.
type Options struct {
	BaseURL       string
	HTTPClient    *http.Client
	TokenProvider TokenProvider
	// StallTimeout ends a chunk upload or download that moves no bytes for this long.
	StallTimeout time.Duration
}

// NewClient constructs a Drive v3 client.
func NewClient(opts Options) *Client {
	base := strings.TrimRight(opts.BaseURL, "/")
	if base == "" {
		base = DefaultBaseURL
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Minute}
	}
	stream := *hc
	stream.Timeout = 0
	stall := opts.StallTimeout
	if stall <= 0 {
		stall = 5 * time.Minute
	}
	tp := opts.TokenProvider
	if tp == nil {
		tp = func(context.Context) (string, error) { return "", types.ErrDriveAuth }
	}
	return &Client{baseURL: base, httpClient: hc, streamClient: &stream, stallTimeout: stall, tokenProvider: tp}
}

func (c *Client) authHeader(ctx context.Context, req *http.Request) error {
	tok, err := c.tokenProvider(ctx)
	if err != nil {
		return fmt.Errorf("%w: %v", types.ErrDriveAuth, err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return nil
}

func (c *Client) GetQuota(ctx context.Context) (*drive.Quota, error) {
	u := c.baseURL + "/drive/v3/about?fields=user(emailAddress),storageQuota(limit,usage,usageInDrive,usageInDriveTrash)"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if err := c.authHeader(ctx, req); err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", types.ErrDriveUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil, mapDriveError(resp)
	}
	var raw struct {
		User struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"user"`
		StorageQuota struct {
			Limit        string `json:"limit"`
			Usage        string `json:"usage"`
			UsageInDrive string `json:"usageInDrive"`
			UsageInTrash string `json:"usageInDriveTrash"`
		} `json:"storageQuota"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	parse := func(s string) int64 {
		v, _ := strconv.ParseInt(s, 10, 64)
		return v
	}
	return &drive.Quota{
		Email:        raw.User.EmailAddress,
		LimitBytes:   parse(raw.StorageQuota.Limit),
		UsedBytes:    parse(raw.StorageQuota.Usage),
		UsageInDrive: parse(raw.StorageQuota.UsageInDrive),
		UsageInTrash: parse(raw.StorageQuota.UsageInTrash),
	}, nil
}

func (c *Client) FindFolder(ctx context.Context, parentID, name string) (*drive.File, error) {
	escapedName := strings.ReplaceAll(name, `'`, `\'`)
	q := fmt.Sprintf("name = '%s' and mimeType = '%s' and trashed = false", escapedName, drive.FolderMIME)
	if parentID != "" {
		q += fmt.Sprintf(" and '%s' in parents", parentID)
	}
	files, err := c.listQuery(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, types.ErrNotFound
	}
	return files[0], nil
}

func (c *Client) EnsureFolder(ctx context.Context, parentID, name string, appProps map[string]string) (*drive.File, error) {
	if existing, err := c.FindFolder(ctx, parentID, name); err == nil {
		return existing, nil
	} else if err != types.ErrNotFound {
		return nil, err
	}
	payload := map[string]any{
		"name":     name,
		"mimeType": drive.FolderMIME,
	}
	if parentID != "" {
		payload["parents"] = []string{parentID}
	}
	if len(appProps) > 0 {
		payload["appProperties"] = appProps
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	u := c.baseURL + "/drive/v3/files?fields=" + url.QueryEscape(fileFields)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := c.authHeader(ctx, req); err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", types.ErrDriveUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil, mapDriveError(resp)
	}
	var f drive.File
	if err := json.NewDecoder(resp.Body).Decode(&f); err != nil {
		return nil, err
	}
	return &f, nil
}

func (c *Client) ListChildren(ctx context.Context, parentID string, includeTrashed bool) ([]*drive.File, error) {
	q := fmt.Sprintf("'%s' in parents", parentID)
	if !includeTrashed {
		q += " and trashed = false"
	}
	return c.listQuery(ctx, q)
}

func (c *Client) ListManagedFiles(ctx context.Context, includeTrashed bool) ([]*drive.File, error) {
	q := fmt.Sprintf("appProperties has { key='hb_v' and value='%s' }", drive.AppPropSchemaVersion)
	if !includeTrashed {
		q += " and trashed = false"
	}
	return c.listQuery(ctx, q)
}

func (c *Client) listQuery(ctx context.Context, q string) ([]*drive.File, error) {
	var all []*drive.File
	pageToken := ""
	for {
		params := url.Values{}
		params.Set("q", q)
		params.Set("pageSize", "1000")
		params.Set("fields", "nextPageToken,files("+fileFields+")")
		if pageToken != "" {
			params.Set("pageToken", pageToken)
		}
		u := c.baseURL + "/drive/v3/files?" + params.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		if err := c.authHeader(ctx, req); err != nil {
			return nil, err
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", types.ErrDriveUnavailable, err)
		}
		if resp.StatusCode >= 400 {
			err := mapDriveError(resp)
			_ = resp.Body.Close()
			return nil, err
		}
		var page struct {
			NextPageToken string        `json:"nextPageToken"`
			Files         []*drive.File `json:"files"`
		}
		decErr := json.NewDecoder(resp.Body).Decode(&page)
		_ = resp.Body.Close()
		if decErr != nil {
			return nil, decErr
		}
		all = append(all, page.Files...)
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}
	return all, nil
}

func (c *Client) GetFile(ctx context.Context, fileID string) (*drive.File, error) {
	u := c.baseURL + "/drive/v3/files/" + url.PathEscape(fileID) + "?fields=" + url.QueryEscape(fileFields)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if err := c.authHeader(ctx, req); err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", types.ErrDriveUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil, mapDriveError(resp)
	}
	var f drive.File
	if err := json.NewDecoder(resp.Body).Decode(&f); err != nil {
		return nil, err
	}
	return &f, nil
}

func (c *Client) InitResumableUpload(ctx context.Context, in drive.ResumableInit) (string, error) {
	meta := map[string]any{
		"name":     in.Name,
		"mimeType": in.MimeType,
	}
	if in.ParentID != "" {
		meta["parents"] = []string{in.ParentID}
	}
	if len(in.AppProperties) > 0 {
		meta["appProperties"] = in.AppProperties
	}
	body, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	u := c.baseURL + "/upload/drive/v3/files?uploadType=resumable&fields=" + url.QueryEscape(fileFields)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	if in.MimeType != "" {
		req.Header.Set("X-Upload-Content-Type", in.MimeType)
	}
	if in.TotalSize >= 0 {
		req.Header.Set("X-Upload-Content-Length", strconv.FormatInt(in.TotalSize, 10))
	}
	if err := c.authHeader(ctx, req); err != nil {
		return "", err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", types.ErrDriveUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return "", mapDriveError(resp)
	}
	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", fmt.Errorf("%w: missing resumable session Location header", types.ErrDriveUnavailable)
	}
	return loc, nil
}

func (c *Client) ProbeUploadOffset(ctx context.Context, sessionURI string, totalSize int64) (drive.ChunkResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, sessionURI, nil)
	if err != nil {
		return drive.ChunkResult{}, err
	}
	req.ContentLength = 0
	totalStr := "*"
	if totalSize >= 0 {
		totalStr = strconv.FormatInt(totalSize, 10)
	}
	req.Header.Set("Content-Range", "bytes */"+totalStr)
	if err := c.authHeader(ctx, req); err != nil {
		return drive.ChunkResult{}, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return drive.ChunkResult{}, fmt.Errorf("%w: %v", types.ErrDriveUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return parseChunkResponse(resp)
}

func (c *Client) UploadChunk(ctx context.Context, sessionURI string, startOffset int64, body io.Reader, chunkLen, totalSize int64) (drive.ChunkResult, error) {
	ctx, guard := newStallGuard(ctx, c.stallTimeout)
	defer guard.close()
	if chunkLen > 0 {
		body = &guardedUpload{r: body, g: guard}
	} else {
		body = nil // Sends Content-Length: 0 instead of a chunked empty body.
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, sessionURI, body)
	if err != nil {
		return drive.ChunkResult{}, err
	}
	req.ContentLength = chunkLen
	totalStr := "*"
	if totalSize >= 0 {
		totalStr = strconv.FormatInt(totalSize, 10)
	}
	if chunkLen == 0 {
		req.Header.Set("Content-Range", "bytes */"+totalStr)
	} else {
		end := startOffset + chunkLen - 1
		req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%s", startOffset, end, totalStr))
	}
	if err := c.authHeader(ctx, req); err != nil {
		return drive.ChunkResult{}, err
	}
	resp, err := c.streamClient.Do(req)
	if err != nil {
		if errors.Is(context.Cause(ctx), errStalled) {
			err = errStalled
		}
		return drive.ChunkResult{}, fmt.Errorf("%w: %v", types.ErrDriveUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return parseChunkResponse(resp)
}

func parseChunkResponse(resp *http.Response) (drive.ChunkResult, error) {
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		var f drive.File
		if err := json.NewDecoder(resp.Body).Decode(&f); err != nil {
			return drive.ChunkResult{}, err
		}
		return drive.ChunkResult{Completed: true, Committed: f.Size, File: &f}, nil
	case http.StatusPermanentRedirect: // 308 Resume Incomplete
		committed := parseRangeCommitted(resp.Header.Get("Range"))
		return drive.ChunkResult{Completed: false, Committed: committed}, nil
	case http.StatusNotFound, http.StatusGone:
		return drive.ChunkResult{}, types.ErrSessionExpired
	default:
		return drive.ChunkResult{}, mapDriveError(resp)
	}
}

func parseRangeCommitted(rangeHdr string) int64 {
	// Format: bytes=0-1048575
	if !strings.HasPrefix(rangeHdr, "bytes=") {
		return 0
	}
	spec := strings.TrimPrefix(rangeHdr, "bytes=")
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return 0
	}
	end, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || end < 0 {
		return 0
	}
	return end + 1
}

func (c *Client) Download(ctx context.Context, fileID string, rangeStart, rangeEnd int64) (io.ReadCloser, int64, error) {
	u := c.baseURL + "/drive/v3/files/" + url.PathEscape(fileID) + "?alt=media"
	ctx, guard := newStallGuard(ctx, c.stallTimeout)
	streaming := false
	defer func() {
		if !streaming {
			guard.close()
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	if rangeStart >= 0 || rangeEnd >= 0 {
		switch {
		case rangeStart >= 0 && rangeEnd >= 0:
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", rangeStart, rangeEnd))
		case rangeStart >= 0:
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", rangeStart))
		default:
			req.Header.Set("Range", fmt.Sprintf("bytes=-%d", rangeEnd))
		}
	}
	if err := c.authHeader(ctx, req); err != nil {
		return nil, 0, err
	}
	resp, err := c.streamClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %v", types.ErrDriveUnavailable, err)
	}
	if resp.StatusCode >= 400 {
		err := mapDriveError(resp)
		_ = resp.Body.Close()
		return nil, 0, err
	}
	streaming = true
	guard.timer.Stop()
	return &guardedDownload{rc: resp.Body, g: guard, ctx: ctx}, resp.ContentLength, nil
}

func (c *Client) UpdateAppProperties(ctx context.Context, fileID string, props map[string]string) (*drive.File, error) {
	return c.patchFile(ctx, fileID, map[string]any{"appProperties": props})
}

func (c *Client) TrashFile(ctx context.Context, fileID string) error {
	_, err := c.patchFile(ctx, fileID, map[string]any{"trashed": true})
	return err
}

func (c *Client) RestoreFromTrash(ctx context.Context, fileID string) (*drive.File, error) {
	return c.patchFile(ctx, fileID, map[string]any{"trashed": false})
}

func (c *Client) patchFile(ctx context.Context, fileID string, payload map[string]any) (*drive.File, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	u := c.baseURL + "/drive/v3/files/" + url.PathEscape(fileID) + "?fields=" + url.QueryEscape(fileFields)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := c.authHeader(ctx, req); err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", types.ErrDriveUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil, mapDriveError(resp)
	}
	var f drive.File
	if err := json.NewDecoder(resp.Body).Decode(&f); err != nil {
		return nil, err
	}
	return &f, nil
}

func (c *Client) GetStartPageToken(ctx context.Context) (string, error) {
	u := c.baseURL + "/drive/v3/changes/startPageToken"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	if err := c.authHeader(ctx, req); err != nil {
		return "", err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", types.ErrDriveUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return "", mapDriveError(resp)
	}
	var raw struct {
		StartPageToken string `json:"startPageToken"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return "", err
	}
	return raw.StartPageToken, nil
}

func (c *Client) ListChanges(ctx context.Context, pageToken string) ([]drive.Change, string, error) {
	params := url.Values{}
	params.Set("pageToken", pageToken)
	params.Set("pageSize", "1000")
	params.Set("fields", "nextPageToken,newStartPageToken,changes(fileId,removed,file("+fileFields+"))")
	u := c.baseURL + "/drive/v3/changes?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	if err := c.authHeader(ctx, req); err != nil {
		return nil, "", err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", types.ErrDriveUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil, "", mapDriveError(resp)
	}
	var raw struct {
		NewStartPageToken string `json:"newStartPageToken"`
		Changes           []struct {
			FileID  string      `json:"fileId"`
			Removed bool        `json:"removed"`
			File    *drive.File `json:"file"`
		} `json:"changes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, "", err
	}
	out := make([]drive.Change, len(raw.Changes))
	for i, ch := range raw.Changes {
		out[i] = drive.Change{FileID: ch.FileID, Removed: ch.Removed, File: ch.File}
	}
	return out, raw.NewStartPageToken, nil
}

func mapDriveError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	msg := string(bytes.TrimSpace(raw))
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: http 401", types.ErrDriveAuth)
	case http.StatusForbidden:
		if strings.Contains(msg, "storageQuotaExceeded") || strings.Contains(msg, "quotaExceeded") {
			return fmt.Errorf("%w: http 403 quota exceeded", types.ErrDriveQuota)
		}
		if strings.Contains(msg, "rateLimitExceeded") || strings.Contains(msg, "userRateLimitExceeded") {
			return &drive.RetryAfterError{Err: types.ErrDriveRateLimit, Delay: parseRetryAfter(resp.Header.Get("Retry-After"))}
		}
		return fmt.Errorf("%w: http 403", types.ErrDriveAuth)
	case http.StatusNotFound:
		return types.ErrNotFound
	case http.StatusTooManyRequests:
		return &drive.RetryAfterError{Err: types.ErrDriveRateLimit, Delay: parseRetryAfter(resp.Header.Get("Retry-After"))}
	default:
		if resp.StatusCode >= 500 {
			return fmt.Errorf("%w: http %d", types.ErrDriveUnavailable, resp.StatusCode)
		}
		return fmt.Errorf("drive: http %d", resp.StatusCode)
	}
}

func parseRetryAfter(hdr string) time.Duration {
	if hdr == "" {
		return 0
	}
	if secs, err := strconv.Atoi(strings.TrimSpace(hdr)); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(hdr); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}
