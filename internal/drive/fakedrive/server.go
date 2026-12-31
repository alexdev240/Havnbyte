package fakedrive

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alexdev240/havnbyte/internal/drive"
)

// FaultMode lets tests inject realistic Google Drive API failure conditions.
type FaultMode struct {
	mu                     sync.Mutex
	FailNextChunkCount     int           // drop connection / 503 after accepting partial bytes
	PartialAcceptOnDrop    int64         // bytes accepted on dropped chunk before failing
	RateLimitNextCount     int           // return 429 with Retry-After
	RateLimitRetryAfter    time.Duration // header value
	ServerErrorNextCount   int           // return 503
	ExpireSessionOnNextPut bool          // return 404/410 on session PUT/probe
	CorruptNextDigest      bool          // report wrong sha256Checksum on completion
	OmitNextDigest         bool          // omit sha256Checksum so client must read back
	AuthRevoked            bool          // return 401 Invalid Credentials
	QuotaExceeded          bool          // return 403 storageQuotaExceeded
	DropFinalResponseOnce  bool          // commit file on server, but return 503 once to simulate ambiguous final response
}

func (f *FaultMode) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	*f = FaultMode{}
}

type storedFile struct {
	file drive.File
	data []byte
}

type uploadSession struct {
	id       string
	init     drive.ResumableInit
	buf      []byte
	expected int64
	expired  bool
	doneFile *drive.File
}

// Server is a faithful HTTP Google Drive API v3 double implementing resumable uploads,
// offset probing (308 + Range), sha256Checksum, appProperties, folders, trash, quota, and changes.
type Server struct {
	HTTPServer *httptest.Server
	Faults     FaultMode

	mu            sync.Mutex
	nextFileID    int
	nextSessionID int
	nextChangeSeq int
	files         map[string]*storedFile
	sessions      map[string]*uploadSession
	changes       []drive.Change
	quotaLimit    int64
	accountEmail  string
}

// NewServer starts an httptest.Server mimicking Google Drive v3 endpoints.
func NewServer() *Server {
	s := &Server{
		files:        make(map[string]*storedFile),
		sessions:     make(map[string]*uploadSession),
		quotaLimit:   2 * 1024 * 1024 * 1024 * 1024, // 2 TiB default
		accountEmail: "owner@example.test",
	}
	s.HTTPServer = httptest.NewServer(http.HandlerFunc(s.serveHTTP))
	return s
}

// Close shuts down the fake Drive server.
func (s *Server) Close() { s.HTTPServer.Close() }

// URL returns the base URL of the fake Drive server.
func (s *Server) URL() string { return s.HTTPServer.URL }

// SetQuotaLimit configures the reported account storage limit.
func (s *Server) SetQuotaLimit(limit int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quotaLimit = limit
}

// FileCount returns the number of files (excluding folders) stored on the fake Drive.
func (s *Server) FileCount(includeTrashed bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, sf := range s.files {
		if sf.file.MimeType == drive.FolderMIME {
			continue
		}
		if !includeTrashed && sf.file.Trashed {
			continue
		}
		n++
	}
	return n
}

// AddForeignFile inserts a file outside Havnbyte management (no appProperties) for recovery tests.
func (s *Server) AddForeignFile(parentID, name string, data []byte) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextFileID++
	id := fmt.Sprintf("foreign-%d", s.nextFileID)
	sh := sha256.Sum256(data)
	md := md5.Sum(data)
	s.files[id] = &storedFile{
		file: drive.File{
			ID:             id,
			Name:           name,
			MimeType:       "application/octet-stream",
			Parents:        []string{parentID},
			Size:           int64(len(data)),
			SHA256Checksum: hex.EncodeToString(sh[:]),
			MD5Checksum:    hex.EncodeToString(md[:]),
			ModifiedTime:   time.Now().UTC(),
		},
		data: append([]byte(nil), data...),
	}
	return id
}

// TrashFileDirect marks a file trashed directly (simulating manual user deletion in Drive).
func (s *Server) TrashFileDirect(fileID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sf, ok := s.files[fileID]; ok {
		sf.file.Trashed = true
		sf.file.ModifiedTime = time.Now().UTC()
		s.changes = append(s.changes, drive.Change{FileID: fileID, File: copyFile(&sf.file)})
	}
}

// DeleteFilePermanent simulates permanent removal directly inside Drive (to test missing detection).
func (s *Server) DeleteFilePermanent(fileID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.files, fileID)
	s.changes = append(s.changes, drive.Change{FileID: fileID, Removed: true})
}

// GetRawBytes returns raw stored content for test assertions.
func (s *Server) GetRawBytes(fileID string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sf, ok := s.files[fileID]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), sf.data...), true
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	// Check global auth fault first.
	s.Faults.mu.Lock()
	authRevoked := s.Faults.AuthRevoked
	s.Faults.mu.Unlock()
	if authRevoked {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error": map[string]any{"code": 401, "message": "Invalid Credentials"},
		})
		return
	}

	p := r.URL.Path
	switch {
	case p == "/drive/v3/about" && r.Method == http.MethodGet:
		// Google answers 400 for an unknown field name, so a typo must fail here too.
		if m := regexp.MustCompile(`storageQuota\(([^)]*)\)`).FindStringSubmatch(r.URL.Query().Get("fields")); m != nil {
			for _, f := range strings.Split(m[1], ",") {
				switch f {
				case "limit", "usage", "usageInDrive", "usageInDriveTrash":
				default:
					writeJSON(w, http.StatusBadRequest, map[string]any{
						"error": map[string]any{"code": 400, "message": "Invalid field selection " + f},
					})
					return
				}
			}
		}
		s.handleAbout(w)
	case p == "/upload/drive/v3/files" && r.Method == http.MethodPost && r.URL.Query().Get("uploadType") == "resumable":
		s.handleInitResumable(w, r)
	case strings.HasPrefix(p, "/upload/session/") && r.Method == http.MethodPut:
		s.handleUploadSessionPut(w, r, strings.TrimPrefix(p, "/upload/session/"))
	case p == "/drive/v3/files" && r.Method == http.MethodPost:
		s.handleCreateMeta(w, r)
	case p == "/drive/v3/files" && r.Method == http.MethodGet:
		s.handleListFiles(w, r)
	case strings.HasPrefix(p, "/drive/v3/files/") && r.Method == http.MethodGet:
		id := strings.TrimPrefix(p, "/drive/v3/files/")
		if r.URL.Query().Get("alt") == "media" {
			s.handleDownloadFile(w, r, id)
		} else {
			s.handleGetFile(w, id)
		}
	case strings.HasPrefix(p, "/drive/v3/files/") && r.Method == http.MethodPatch:
		s.handlePatchFile(w, r, strings.TrimPrefix(p, "/drive/v3/files/"))
	case p == "/drive/v3/changes/startPageToken" && r.Method == http.MethodGet:
		s.mu.Lock()
		tok := strconv.Itoa(len(s.changes))
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"startPageToken": tok})
	case p == "/drive/v3/changes" && r.Method == http.MethodGet:
		s.handleListChanges(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) handleAbout(w http.ResponseWriter) {
	s.mu.Lock()
	var used, inDrive, inTrash int64
	for _, sf := range s.files {
		if sf.file.MimeType == drive.FolderMIME {
			continue
		}
		used += sf.file.Size
		if sf.file.Trashed {
			inTrash += sf.file.Size
		} else {
			inDrive += sf.file.Size
		}
	}
	limit := s.quotaLimit
	email := s.accountEmail
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"user": map[string]string{"emailAddress": email},
		"storageQuota": map[string]string{
			"limit":             strconv.FormatInt(limit, 10),
			"usage":             strconv.FormatInt(used, 10),
			"usageInDrive":      strconv.FormatInt(inDrive, 10),
			"usageInDriveTrash": strconv.FormatInt(inTrash, 10),
		},
	})
}

func (s *Server) handleCreateMeta(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name          string            `json:"name"`
		MimeType      string            `json:"mimeType"`
		Parents       []string          `json:"parents"`
		AppProperties map[string]string `json:"appProperties"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"code": 400, "message": err.Error()}})
		return
	}
	s.mu.Lock()
	s.nextFileID++
	id := fmt.Sprintf("drv-%d", s.nextFileID)
	f := drive.File{
		ID:            id,
		Name:          body.Name,
		MimeType:      body.MimeType,
		Parents:       body.Parents,
		AppProperties: copyMap(body.AppProperties),
		ModifiedTime:  time.Now().UTC(),
	}
	s.files[id] = &storedFile{file: f}
	s.changes = append(s.changes, drive.Change{FileID: id, File: copyFile(&f)})
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []drive.File
	for _, sf := range s.files {
		if matchesFakeQuery(&sf.file, q) {
			matched = append(matched, *copyFile(&sf.file))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": matched})
}

func matchesFakeQuery(f *drive.File, q string) bool {
	if q == "" {
		return true
	}
	// Handle "appProperties has { key='...' and value='...' }" before splitting on " and ".
	for {
		idx := strings.Index(q, "appProperties has {")
		if idx < 0 {
			break
		}
		end := strings.IndexByte(q[idx:], '}')
		if end < 0 {
			break
		}
		clause := q[idx : idx+end+1]
		inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(clause, "appProperties has {"), "}"))
		var pk, pv string
		for _, p := range strings.Split(inner, " and ") {
			p = strings.TrimSpace(p)
			if strings.HasPrefix(p, "key=") {
				pk = strings.Trim(strings.TrimPrefix(p, "key="), "'")
			} else if strings.HasPrefix(p, "value=") {
				pv = strings.Trim(strings.TrimPrefix(p, "value="), "'")
			}
		}
		if f.AppProperties[pk] != pv {
			return false
		}
		q = strings.TrimSpace(q[:idx] + " " + q[idx+end+1:])
		q = strings.TrimPrefix(q, "and ")
		q = strings.TrimSuffix(q, " and")
	}
	if q == "" {
		return true
	}
	clauses := strings.Split(q, " and ")
	for _, c := range clauses {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		switch {
		case c == "trashed = false":
			if f.Trashed {
				return false
			}
		case c == "trashed = true":
			if !f.Trashed {
				return false
			}
		case strings.Contains(c, " in parents"):
			val := strings.Trim(strings.TrimSuffix(c, " in parents"), "'")
			found := false
			for _, p := range f.Parents {
				if p == val {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		case strings.HasPrefix(c, "name = "):
			val := strings.Trim(strings.TrimPrefix(c, "name = "), "'")
			val = strings.ReplaceAll(val, `\'`, `'`)
			if f.Name != val {
				return false
			}
		case strings.HasPrefix(c, "mimeType = "):
			val := strings.Trim(strings.TrimPrefix(c, "mimeType = "), "'")
			if f.MimeType != val {
				return false
			}
		}
	}
	return true
}

func (s *Server) handleGetFile(w http.ResponseWriter, id string) {
	s.mu.Lock()
	sf, ok := s.files[id]
	s.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": 404, "message": "File not found"}})
		return
	}
	writeJSON(w, http.StatusOK, sf.file)
}

func (s *Server) handleDownloadFile(w http.ResponseWriter, r *http.Request, id string) {
	s.mu.Lock()
	sf, ok := s.files[id]
	if !ok {
		s.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": 404, "message": "File not found"}})
		return
	}
	data := append([]byte(nil), sf.data...)
	s.mu.Unlock()

	total := int64(len(data))
	if rh := r.Header.Get("Range"); strings.HasPrefix(rh, "bytes=") {
		spec := strings.TrimPrefix(rh, "bytes=")
		parts := strings.SplitN(spec, "-", 2)
		start, end := int64(0), total-1
		if parts[0] != "" {
			start, _ = strconv.ParseInt(parts[0], 10, 64)
		}
		if len(parts) == 2 && parts[1] != "" {
			end, _ = strconv.ParseInt(parts[1], 10, 64)
		}
		if end >= total {
			end = total - 1
		}
		if start < 0 || start > end || total == 0 {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[start : end+1])
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, bytes.NewReader(data))
}

func (s *Server) handlePatchFile(w http.ResponseWriter, r *http.Request, id string) {
	var body struct {
		Trashed       *bool             `json:"trashed"`
		AppProperties map[string]string `json:"appProperties"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"code": 400, "message": err.Error()}})
		return
	}
	s.mu.Lock()
	sf, ok := s.files[id]
	if !ok {
		s.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": 404, "message": "File not found"}})
		return
	}
	if body.Trashed != nil {
		sf.file.Trashed = *body.Trashed
	}
	if body.AppProperties != nil {
		if sf.file.AppProperties == nil {
			sf.file.AppProperties = make(map[string]string)
		}
		for k, v := range body.AppProperties {
			sf.file.AppProperties[k] = v
		}
	}
	sf.file.ModifiedTime = time.Now().UTC()
	out := *copyFile(&sf.file)
	s.changes = append(s.changes, drive.Change{FileID: id, File: copyFile(&sf.file)})
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleInitResumable(w http.ResponseWriter, r *http.Request) {
	s.Faults.mu.Lock()
	quotaErr := s.Faults.QuotaExceeded
	s.Faults.mu.Unlock()
	if quotaErr {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": map[string]any{
				"code":    403,
				"message": "The user's Drive storage quota has been exceeded.",
				"errors":  []map[string]string{{"reason": "storageQuotaExceeded"}},
			},
		})
		return
	}

	var meta struct {
		Name          string            `json:"name"`
		MimeType      string            `json:"mimeType"`
		Parents       []string          `json:"parents"`
		AppProperties map[string]string `json:"appProperties"`
	}
	if err := json.NewDecoder(r.Body).Decode(&meta); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"code": 400, "message": err.Error()}})
		return
	}
	total, _ := strconv.ParseInt(r.Header.Get("X-Upload-Content-Length"), 10, 64)
	parentID := ""
	if len(meta.Parents) > 0 {
		parentID = meta.Parents[0]
	}

	s.mu.Lock()
	s.nextSessionID++
	sid := fmt.Sprintf("sess-%d", s.nextSessionID)
	s.sessions[sid] = &uploadSession{
		id: sid,
		init: drive.ResumableInit{
			Name:          meta.Name,
			ParentID:      parentID,
			MimeType:      meta.MimeType,
			TotalSize:     total,
			AppProperties: copyMap(meta.AppProperties),
		},
		expected: total,
	}
	s.mu.Unlock()

	w.Header().Set("Location", s.URL()+"/upload/session/"+sid)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleUploadSessionPut(w http.ResponseWriter, r *http.Request, sid string) {
	// Check transient faults.
	s.Faults.mu.Lock()
	if s.Faults.ExpireSessionOnNextPut {
		s.Faults.ExpireSessionOnNextPut = false
		s.Faults.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": 404, "message": "Session expired"}})
		return
	}
	if s.Faults.RateLimitNextCount > 0 {
		s.Faults.RateLimitNextCount--
		delay := s.Faults.RateLimitRetryAfter
		s.Faults.mu.Unlock()
		if delay > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(delay.Seconds())))
		}
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": map[string]any{"code": 429, "message": "Rate Limit Exceeded"}})
		return
	}
	if s.Faults.ServerErrorNextCount > 0 {
		s.Faults.ServerErrorNextCount--
		s.Faults.mu.Unlock()
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]any{"code": 503, "message": "Backend Error"}})
		return
	}
	failChunk := s.Faults.FailNextChunkCount > 0
	partialAccept := s.Faults.PartialAcceptOnDrop
	if failChunk {
		s.Faults.FailNextChunkCount--
	}
	s.Faults.mu.Unlock()

	s.mu.Lock()
	sess, ok := s.sessions[sid]
	if !ok || sess.expired {
		s.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": 404, "message": "Upload session not found"}})
		return
	}

	cr := r.Header.Get("Content-Range")
	// Status probe: Content-Range: bytes */TOTAL or bytes */*
	if strings.HasPrefix(cr, "bytes */") {
		if sess.doneFile != nil {
			out := *copyFile(sess.doneFile)
			s.mu.Unlock()
			writeJSON(w, http.StatusOK, out)
			return
		}
		committed := int64(len(sess.buf))
		s.mu.Unlock()
		if committed > 0 {
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", committed-1))
		}
		w.WriteHeader(http.StatusPermanentRedirect) // 308 Resume Incomplete
		return
	}

	start, end, total, err := parseContentRange(cr)
	if err != nil {
		s.mu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"code": 400, "message": err.Error()}})
		return
	}
	chunk, err := io.ReadAll(r.Body)
	if err != nil {
		s.mu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"code": 400, "message": err.Error()}})
		return
	}

	// Simulate partial accept followed by connection/503 failure.
	if failChunk {
		if partialAccept > 0 && partialAccept <= int64(len(chunk)) && start == int64(len(sess.buf)) {
			sess.buf = append(sess.buf, chunk[:partialAccept]...)
		}
		s.mu.Unlock()
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]any{"code": 503, "message": "Simulated mid-chunk failure"}})
		return
	}

	// Stale offset check: accept only bytes starting at current offset (or ignore already-committed prefix).
	cur := int64(len(sess.buf))
	if start > cur {
		if cur > 0 {
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", cur-1))
		}
		s.mu.Unlock()
		w.WriteHeader(http.StatusPermanentRedirect)
		return
	}
	if start < cur {
		skip := cur - start
		if skip < int64(len(chunk)) {
			chunk = chunk[skip:]
		} else {
			chunk = nil
		}
	}
	sess.buf = append(sess.buf, chunk...)
	_ = end
	if total > 0 {
		sess.expected = total
	}

	if int64(len(sess.buf)) < sess.expected {
		committed := int64(len(sess.buf))
		s.mu.Unlock()
		if committed > 0 {
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", committed-1))
		}
		w.WriteHeader(http.StatusPermanentRedirect)
		return
	}

	// Upload complete — finalize file.
	if sess.doneFile == nil {
		s.nextFileID++
		id := fmt.Sprintf("drv-%d", s.nextFileID)
		sh := sha256.Sum256(sess.buf)
		md := md5.Sum(sess.buf)
		shaHex := hex.EncodeToString(sh[:])

		s.Faults.mu.Lock()
		corrupt := s.Faults.CorruptNextDigest
		s.Faults.CorruptNextDigest = false
		omit := s.Faults.OmitNextDigest
		s.Faults.OmitNextDigest = false
		dropFinal := s.Faults.DropFinalResponseOnce
		s.Faults.DropFinalResponseOnce = false
		s.Faults.mu.Unlock()

		if corrupt {
			shaHex = strings.Repeat("0", 64)
		}
		if omit {
			shaHex = ""
		}

		f := drive.File{
			ID:             id,
			Name:           sess.init.Name,
			MimeType:       sess.init.MimeType,
			Parents:        []string{sess.init.ParentID},
			Size:           int64(len(sess.buf)),
			SHA256Checksum: shaHex,
			MD5Checksum:    hex.EncodeToString(md[:]),
			AppProperties:  copyMap(sess.init.AppProperties),
			ModifiedTime:   time.Now().UTC(),
		}
		s.files[id] = &storedFile{file: f, data: append([]byte(nil), sess.buf...)}
		s.changes = append(s.changes, drive.Change{FileID: id, File: copyFile(&f)})
		sess.doneFile = copyFile(&f)

		if dropFinal {
			s.mu.Unlock()
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]any{"code": 503, "message": "Simulated ambiguous final response"}})
			return
		}
	}
	out := *copyFile(sess.doneFile)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleListChanges(w http.ResponseWriter, r *http.Request) {
	tok, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
	s.mu.Lock()
	defer s.mu.Unlock()
	if tok < 0 || tok > len(s.changes) {
		tok = len(s.changes)
	}
	var out []map[string]any
	for _, c := range s.changes[tok:] {
		m := map[string]any{
			"fileId":  c.FileID,
			"removed": c.Removed,
		}
		if c.File != nil {
			m["file"] = c.File
		}
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"changes":           out,
		"newStartPageToken": strconv.Itoa(len(s.changes)),
	})
}

func parseContentRange(hdr string) (start, end, total int64, err error) {
	if !strings.HasPrefix(hdr, "bytes ") {
		return 0, 0, 0, errors.New("missing bytes prefix")
	}
	parts := strings.SplitN(strings.TrimPrefix(hdr, "bytes "), "/", 2)
	if len(parts) != 2 {
		return 0, 0, 0, errors.New("invalid Content-Range")
	}
	total = -1
	if parts[1] != "*" {
		total, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return 0, 0, 0, err
		}
	}
	rangeParts := strings.SplitN(parts[0], "-", 2)
	if len(rangeParts) != 2 {
		return 0, 0, 0, errors.New("invalid range bounds")
	}
	start, err = strconv.ParseInt(rangeParts[0], 10, 64)
	if err != nil {
		return 0, 0, 0, err
	}
	end, err = strconv.ParseInt(rangeParts[1], 10, 64)
	if err != nil {
		return 0, 0, 0, err
	}
	return start, end, total, nil
}

func copyMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func copyFile(f *drive.File) *drive.File {
	cp := *f
	cp.Parents = append([]string(nil), f.Parents...)
	cp.AppProperties = copyMap(f.AppProperties)
	return &cp
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
