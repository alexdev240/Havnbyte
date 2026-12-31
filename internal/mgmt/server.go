package mgmt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/drive"
	"github.com/alexdev240/havnbyte/internal/drive/google"
	"github.com/alexdev240/havnbyte/internal/staging"
	"github.com/alexdev240/havnbyte/internal/transfer"
	"github.com/alexdev240/havnbyte/internal/types"
	"github.com/alexdev240/havnbyte/internal/version"
)

// OpsHook provides optional operations callbacks (notifications, reports, forecasting, schedules)
// wired in M5 without coupling mgmt to ops internals.
type OpsHook interface {
	ListNotificationChannels(ctx context.Context) ([]map[string]any, error)
	SaveNotificationChannel(ctx context.Context, body json.RawMessage) (map[string]any, error)
	DeleteNotificationChannel(ctx context.Context, id string) error
	TestNotificationChannel(ctx context.Context, id string) error
	ListReportSchedules(ctx context.Context) ([]map[string]any, error)
	SaveReportSchedule(ctx context.Context, body json.RawMessage) (map[string]any, error)
	DeleteReportSchedule(ctx context.Context, id string) error
	PreviewReport(ctx context.Context, id string) (map[string]any, error)
	TestReport(ctx context.Context, id string) error
	ListBandwidthSchedules(ctx context.Context) ([]map[string]any, error)
	SaveBandwidthSchedule(ctx context.Context, body json.RawMessage) (map[string]any, error)
	DeleteBandwidthSchedule(ctx context.Context, id string) error
	GetForecast(ctx context.Context) (map[string]any, error)
	ListHistory(ctx context.Context, granularity string, limit int) ([]map[string]any, error)
}

// Server serves the management dashboard, REST API, SSE stream, and health probes.
type Server struct {
	db         *catalog.DB
	kr         *crypto.Keyring
	staging    *staging.Store
	engine     *transfer.Engine
	auth       *AuthManager
	oauth      *OAuthManager
	sse        *SSEHub
	dataDir    string
	s3Endpoint string
	tlsDir     string
	uiHandler  http.Handler
	ops        OpsHook
	startedAt  time.Time
}

// Options configures the management HTTP server.
type Options struct {
	DB         *catalog.DB
	Keyring    *crypto.Keyring
	Staging    *staging.Store
	Engine     *transfer.Engine
	Auth       *AuthManager
	OAuth      *OAuthManager
	SSE        *SSEHub
	DataDir    string
	S3Endpoint string
	UIHandler  http.Handler
	Ops        OpsHook
}

func NewServer(opts Options) *Server {
	sse := opts.SSE
	if sse == nil {
		sse = NewSSEHub()
	}
	auth := opts.Auth
	if auth == nil {
		auth = NewAuthManager(opts.DB, opts.DataDir, false, time.Now)
	}
	oauth := opts.OAuth
	if oauth == nil {
		oauth = NewOAuthManager(opts.DB, opts.Keyring)
	}
	s3ep := opts.S3Endpoint
	if s3ep == "" {
		s3ep = "http://localhost:9000"
	}
	return &Server{
		db:         opts.DB,
		kr:         opts.Keyring,
		staging:    opts.Staging,
		engine:     opts.Engine,
		auth:       auth,
		oauth:      oauth,
		sse:        sse,
		dataDir:    opts.DataDir,
		s3Endpoint: s3ep,
		tlsDir:     filepath.Join(opts.DataDir, "tls"),
		uiHandler:  opts.UIHandler,
		ops:        opts.Ops,
		startedAt:  time.Now(),
	}
}

func (s *Server) SetOpsHook(h OpsHook) { s.ops = h }
func (s *Server) SSE() *SSEHub         { return s.sse }

// Handler returns the management http.Handler with security headers.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Redacted LAN health endpoints (Uptime Kuma friendly; zero secrets).
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)

	// Public setup/auth entrypoints.
	mux.HandleFunc("GET /api/setup/status", s.handleSetupStatus)
	mux.HandleFunc("POST /api/setup/claim", s.handleClaim)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/auth/me", s.handleMe)
	mux.HandleFunc("GET /api/auth/oidc/login", s.handleOIDCLogin)
	mux.HandleFunc("GET /api/auth/oidc/callback", s.handleOIDCCallback)
	mux.HandleFunc("GET /api/auth/google/callback", s.handleGoogleCallback)
	mux.HandleFunc("GET /api/network/ca.pem", s.handleDownloadCA)

	// Authenticated owner API routes (session + CSRF required).
	mux.HandleFunc("GET /api/events", s.auth.RequireOwner(func(w http.ResponseWriter, r *http.Request, _ *Session) {
		s.sse.ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /api/overview", s.auth.RequireOwner(s.handleOverview))

	// Buckets
	mux.HandleFunc("GET /api/buckets", s.auth.RequireOwner(s.handleListBuckets))
	mux.HandleFunc("POST /api/buckets", s.auth.RequireOwner(s.handleCreateBucket))
	mux.HandleFunc("PUT /api/buckets/{id}", s.auth.RequireOwner(s.handleUpdateBucket))
	mux.HandleFunc("DELETE /api/buckets/{id}", s.auth.RequireOwner(s.handleDeleteBucket))
	mux.HandleFunc("GET /api/buckets/{id}/retention-preview", s.auth.RequireOwner(s.handleRetentionPreview))
	mux.HandleFunc("POST /api/buckets/{id}/retention-apply", s.auth.RequireOwner(s.handleRetentionApply))

	// Files
	mux.HandleFunc("GET /api/files", s.auth.RequireOwner(s.handleListFiles))
	mux.HandleFunc("GET /api/files/download", s.auth.RequireOwner(s.handleDownloadFile))
	mux.HandleFunc("POST /api/files/trash", s.auth.RequireOwner(s.handleTrashFiles))
	mux.HandleFunc("POST /api/files/{objectId}/restore", s.auth.RequireOwner(s.handleRestoreMissing))

	// Transfers
	mux.HandleFunc("GET /api/transfers", s.auth.RequireOwner(s.handleListTransfers))
	mux.HandleFunc("POST /api/transfers/{id}/retry", s.auth.RequireOwner(s.handleRetryTransfer))
	mux.HandleFunc("POST /api/transfers/{id}/cancel", s.auth.RequireOwner(s.handleCancelTransfer))

	// Access Keys
	mux.HandleFunc("GET /api/keys", s.auth.RequireOwner(s.handleListKeys))
	mux.HandleFunc("POST /api/keys", s.auth.RequireOwner(s.handleCreateKey))
	mux.HandleFunc("PUT /api/keys/{id}/grants", s.auth.RequireOwner(s.handleUpdateKeyGrants))
	mux.HandleFunc("POST /api/keys/{id}/rotate", s.auth.RequireOwner(s.handleRotateKey))
	mux.HandleFunc("POST /api/keys/{id}/revoke", s.auth.RequireOwner(s.handleRevokeKey))

	// Activity & Incidents
	mux.HandleFunc("GET /api/activity", s.auth.RequireOwner(s.handleListActivity))
	mux.HandleFunc("GET /api/incidents", s.auth.RequireOwner(s.handleListIncidents))

	// Settings, Google OAuth, Pocket ID OIDC, TLS, Export/Import, Discovery, Diagnostics
	mux.HandleFunc("GET /api/settings", s.auth.RequireOwner(s.handleGetSettings))
	mux.HandleFunc("PUT /api/settings/general", s.auth.RequireOwner(s.handleSaveGeneralSettings))
	mux.HandleFunc("PUT /api/settings/google", s.auth.RequireOwner(s.handleSaveGoogleOAuth))
	mux.HandleFunc("POST /api/settings/google/start", s.auth.RequireOwner(s.handleStartGoogleOAuth))
	mux.HandleFunc("POST /api/settings/google/validate-uri", s.auth.RequireOwner(s.handleValidateRedirectURI))
	mux.HandleFunc("PUT /api/settings/oidc", s.auth.RequireOwner(s.handleSaveOIDC))
	mux.HandleFunc("GET /api/settings/tls", s.auth.RequireOwner(s.handleGetTLS))
	mux.HandleFunc("POST /api/settings/tls/generate", s.auth.RequireOwner(s.handleGenerateTLS))
	mux.HandleFunc("POST /api/settings/tls/custom", s.auth.RequireOwner(s.handleUploadCustomTLS))
	mux.HandleFunc("POST /api/export", s.auth.RequireOwner(s.handleExportConfig))
	mux.HandleFunc("POST /api/import", s.auth.RequireOwner(s.handleImportConfig))
	mux.HandleFunc("POST /api/recovery/discover", s.auth.RequireOwner(s.handleDiscover))
	mux.HandleFunc("POST /api/recovery/reconcile", s.auth.RequireOwner(s.handleReconcile))
	mux.HandleFunc("GET /api/diagnostics", s.auth.RequireOwner(s.handleDiagnostics))

	// Operations (M5 hooks)
	mux.HandleFunc("GET /api/notifications", s.auth.RequireOwner(s.handleListNotifications))
	mux.HandleFunc("POST /api/notifications", s.auth.RequireOwner(s.handleSaveNotification))
	mux.HandleFunc("DELETE /api/notifications/{id}", s.auth.RequireOwner(s.handleDeleteNotification))
	mux.HandleFunc("POST /api/notifications/{id}/test", s.auth.RequireOwner(s.handleTestNotification))

	mux.HandleFunc("GET /api/reports", s.auth.RequireOwner(s.handleListReports))
	mux.HandleFunc("POST /api/reports", s.auth.RequireOwner(s.handleSaveReport))
	mux.HandleFunc("DELETE /api/reports/{id}", s.auth.RequireOwner(s.handleDeleteReport))
	mux.HandleFunc("POST /api/reports/{id}/preview", s.auth.RequireOwner(s.handlePreviewReport))
	mux.HandleFunc("POST /api/reports/{id}/test", s.auth.RequireOwner(s.handleTestReport))

	mux.HandleFunc("GET /api/schedules", s.auth.RequireOwner(s.handleListSchedules))
	mux.HandleFunc("POST /api/schedules", s.auth.RequireOwner(s.handleSaveSchedule))
	mux.HandleFunc("DELETE /api/schedules/{id}", s.auth.RequireOwner(s.handleDeleteSchedule))

	mux.HandleFunc("GET /api/history", s.auth.RequireOwner(s.handleListHistory))
	mux.HandleFunc("GET /api/forecast", s.auth.RequireOwner(s.handleGetForecast))

	if s.uiHandler != nil {
		mux.Handle("/", s.uiHandler)
	}

	return withSecurityHeaders(mux)
}

func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// advertisedS3Endpoint returns the S3 URL to show the owner. The default is localhost, which is
// useless to S3 clients on other machines, so a dashboard opened by LAN IP shows that IP instead.
// A proxy hostname may not reach the S3 port, so it is never guessed.
func (s *Server) advertisedS3Endpoint(r *http.Request) string {
	u, err := url.Parse(s.s3Endpoint)
	if err != nil || u.Hostname() != "localhost" {
		return s.s3Endpoint
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
		return s.s3Endpoint
	}
	u.Host = net.JoinHostPort(ip.String(), u.Port())
	return u.String()
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeAPIJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if err := s.db.QuickCheck(r.Context()); err != nil {
		writeAPIJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unready", "database": "error"})
		return
	}
	if s.staging != nil {
		if err := s.staging.CheckMount(); err != nil {
			writeAPIJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unready", "cache": "unavailable"})
			return
		}
	}
	openInc, _ := s.db.ListIncidents(r.Context(), true, 50)
	hasCritical := false
	for _, inc := range openInc {
		if inc.Severity == "critical" {
			hasCritical = true
			break
		}
	}
	if hasCritical {
		writeAPIJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "degraded", "openCritical": true})
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"status": "ready"})
}

func (s *Server) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	hasOwner, err := s.auth.HasOwner(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	oidcCfg, _ := s.oauth.LoadOIDCConfig(r.Context())
	gCfg, _ := s.oauth.LoadGoogleConfig(r.Context())
	buckets, _ := s.db.ListBuckets(r.Context())
	keys, _ := s.db.ListAccessKeys(r.Context())
	writeAPIJSON(w, http.StatusOK, map[string]any{
		"claimed":         hasOwner,
		"oidcEnabled":     oidcCfg.Enabled && oidcCfg.Issuer != "",
		"oidcDisplayName": oidcCfg.DisplayName,
		"driveConnected":  gCfg.RefreshToken != "",
		"bucketCount":     len(buckets),
		"accessKeyCount":  len(keys),
		"s3Endpoint":      s.advertisedS3Endpoint(r),
		"version":         version.Version,
	})
}

func (s *Server) handleClaim(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ClaimToken string `json:"claimToken"`
		Username   string `json:"username"`
		Password   string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "Invalid request body")
		return
	}
	sess, err := s.auth.ClaimOwner(r.Context(), strings.TrimSpace(body.ClaimToken), strings.TrimSpace(body.Username), body.Password)
	if err != nil {
		writeAPIError(w, http.StatusForbidden, "claim_failed", err.Error())
		return
	}
	s.auth.SetSessionCookie(w, r, sess)
	writeAPIJSON(w, http.StatusOK, map[string]any{"username": sess.Username, "csrfToken": sess.CSRFToken})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "Invalid request body")
		return
	}
	sess, err := s.auth.Login(r.Context(), strings.TrimSpace(body.Username), body.Password, r.RemoteAddr, r.UserAgent())
	if err != nil {
		writeAPIError(w, http.StatusUnauthorized, "login_failed", err.Error())
		return
	}
	s.auth.SetSessionCookie(w, r, sess)
	writeAPIJSON(w, http.StatusOK, map[string]any{"username": sess.Username, "csrfToken": sess.CSRFToken})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if sess, err := s.auth.ValidateRequest(r); err == nil {
		if !s.auth.VerifyCSRF(r, sess) {
			writeAPIError(w, http.StatusForbidden, "csrf_invalid", "Missing or invalid CSRF token")
			return
		}
		_ = s.auth.DeleteSession(r.Context(), sess.ID)
	}
	s.auth.ClearSessionCookie(w)
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	sess, err := s.auth.ValidateRequest(r)
	if err != nil {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized", "Not signed in")
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"username": sess.Username, "csrfToken": sess.CSRFToken})
}

func (s *Server) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	u, err := s.oauth.StartOIDCLogin(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, "oidc_unavailable", err.Error())
		return
	}
	http.Redirect(w, r, u, http.StatusFound)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if errParam := r.URL.Query().Get("error"); errParam != "" {
		http.Redirect(w, r, "/login?error="+urlQuery("Identity provider error: "+errParam), http.StatusFound)
		return
	}
	issuer, sub, err := s.oauth.CompleteOIDCLogin(r.Context(), r.URL.Query().Get("state"), r.URL.Query().Get("code"))
	if err != nil {
		http.Redirect(w, r, "/login?error="+urlQuery(err.Error()), http.StatusFound)
		return
	}
	sess, err := s.auth.LoginOIDC(r.Context(), issuer, sub, r.RemoteAddr, r.UserAgent())
	if err != nil {
		http.Redirect(w, r, "/login?error="+urlQuery(err.Error()), http.StatusFound)
		return
	}
	s.auth.SetSessionCookie(w, r, sess)
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) handleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	if errParam := r.URL.Query().Get("error"); errParam != "" {
		http.Redirect(w, r, "/settings?oauth=error&msg="+urlQuery(errParam), http.StatusFound)
		return
	}
	_, err := s.oauth.CompleteGoogleAuth(r.Context(), r.URL.Query().Get("state"), r.URL.Query().Get("code"))
	if err != nil {
		http.Redirect(w, r, "/settings?oauth=error&msg="+urlQuery(err.Error()), http.StatusFound)
		return
	}
	drvClient := google.NewClient(google.Options{TokenProvider: s.oauth.TokenProvider})
	if q, qErr := drvClient.GetQuota(r.Context()); qErr == nil {
		cfg, _ := s.oauth.LoadGoogleConfig(r.Context())
		cfg.ConnectedEmail = q.Email
		_ = s.oauth.SaveGoogleConfig(r.Context(), *cfg)
	}
	if s.engine != nil {
		s.engine.SetDriveAdapter(r.Context(), drvClient)
	}
	http.Redirect(w, r, "/settings?oauth=connected", http.StatusFound)
}

func (s *Server) handleDownloadCA(w http.ResponseWriter, _ *http.Request) {
	caPath := filepath.Join(s.tlsDir, "ca.crt")
	data, err := os.ReadFile(caPath)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "no_ca", "Local CA certificate has not been generated yet")
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="havnbyte-local-ca.crt"`)
	_, _ = w.Write(data)
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request, _ *Session) {
	ctx := r.Context()
	buckets, _ := s.db.ListBuckets(ctx)
	activeJobs, _ := s.db.ListJobs(ctx, true, 50)
	for i := range activeJobs {
		if s.engine != nil {
			done, rate := s.engine.JobLiveProgress(activeJobs[i].ID)
			if done > activeJobs[i].BytesDone {
				activeJobs[i].BytesDone = done
			}
			activeJobs[i].RateBps = rate
		}
	}
	openInc, _ := s.db.ListIncidents(ctx, true, 50)

	var cacheTotal, cacheFree, cacheReserved, cacheHeadroom, cacheUsed, pendingBytes int64
	if s.staging != nil {
		cacheTotal, cacheFree, cacheReserved, cacheHeadroom, _ = s.staging.Stats()
	}
	cacheUsed, pendingBytes, _ = s.db.SumStagedBytes(ctx)

	var driveUsed, driveLimit, driveTrash int64
	var driveEmail string
	_ = s.db.SQL().QueryRowContext(ctx, `
		SELECT account_email, storage_used_bytes, storage_limit_bytes, storage_trash_bytes FROM drive_sync_state WHERE id = 1;
	`).Scan(&driveEmail, &driveUsed, &driveLimit, &driveTrash)

	var managedBytes int64
	for _, b := range buckets {
		managedBytes += b.UsedBytes
	}

	dayStart := time.Now().UTC().Truncate(24 * time.Hour).Unix()
	var verifiedToday int64
	_ = s.db.SQL().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM object_generations WHERE state = 'verified' AND verified_at >= ?;
	`, dayStart).Scan(&verifiedToday)

	var localOnlyCount int64
	_ = s.db.SQL().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM objects o JOIN object_generations g ON g.id = o.current_generation_id
		WHERE o.deleted = 0 AND g.state = 'local_only';
	`).Scan(&localOnlyCount)

	var oldestUnverified sqlNullInt
	_ = s.db.SQL().QueryRowContext(ctx, `
		SELECT MIN(created_at) FROM object_generations WHERE state IN ('local_only', 'staged', 'uploading');
	`).Scan(&oldestUnverified.v)

	gCfg, _ := s.oauth.LoadGoogleConfig(ctx)
	allObjs, _ := s.db.ListObjects(ctx, "", "", true)
	recent := allObjs
	if len(recent) > 10 {
		recent = recent[len(recent)-10:]
	}

	status := "healthy"
	if gCfg.RefreshToken == "" {
		status = "unconfigured"
	}
	for _, inc := range openInc {
		if inc.Severity == "critical" {
			status = "degraded"
			break
		}
		if status == "healthy" {
			status = "warning"
		}
	}

	var oldestPtr *int64
	if oldestUnverified.v > 0 {
		v := oldestUnverified.v
		oldestPtr = &v
	}

	if activeJobs == nil {
		activeJobs = []types.TransferJob{}
	}
	if openInc == nil {
		openInc = []types.Incident{}
	}
	if recent == nil {
		recent = []types.ObjectSummary{}
	}

	writeAPIJSON(w, http.StatusOK, map[string]any{
		"status":           status,
		"driveConnected":   gCfg.RefreshToken != "",
		"driveEmail":       driveEmail,
		"driveUsedBytes":   driveUsed,
		"driveLimitBytes":  driveLimit,
		"driveTrashBytes":  driveTrash,
		"managedBytes":     managedBytes,
		"cacheUsedBytes":   cacheUsed,
		"cacheTotalBytes":  cacheTotal,
		"cacheFreeBytes":   cacheFree,
		"cacheReserved":    cacheReserved,
		"cacheHeadroom":    cacheHeadroom,
		"pendingBytes":     pendingBytes,
		"localOnlyCount":   localOnlyCount,
		"oldestUnverified": oldestPtr,
		"verifiedToday":    verifiedToday,
		"activeTransfers":  activeJobs,
		"openIncidents":    openInc,
		"recentBackups":    recent,
		"bucketCount":      len(buckets),
		"s3Endpoint":       s.advertisedS3Endpoint(r),
		"uptimeSeconds":    int64(time.Since(s.startedAt).Seconds()),
	})
}

type sqlNullInt struct{ v int64 }

func (s *Server) handleListBuckets(w http.ResponseWriter, r *http.Request, _ *Session) {
	buckets, err := s.db.ListBuckets(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if buckets == nil {
		buckets = []types.Bucket{}
	}
	writeAPIJSON(w, http.StatusOK, buckets)
}

func (s *Server) handleCreateBucket(w http.ResponseWriter, r *http.Request, sess *Session) {
	var body types.Bucket
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "Invalid bucket payload")
		return
	}
	body.Name = strings.TrimSpace(strings.ToLower(body.Name))
	if body.Name == "" || strings.ContainsAny(body.Name, "/\\ ") {
		writeAPIError(w, http.StatusBadRequest, "invalid_name", "Bucket name must be lowercase without spaces or slashes")
		return
	}
	created, err := s.db.CreateBucket(r.Context(), body)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "create_failed", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "bucket.create", "bucket", created.Name, "ok", map[string]any{"ackMode": created.AckMode})
	writeAPIJSON(w, http.StatusCreated, created)
}

func (s *Server) handleUpdateBucket(w http.ResponseWriter, r *http.Request, sess *Session) {
	id := r.PathValue("id")
	var body types.Bucket
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "Invalid bucket payload")
		return
	}
	body.ID = id
	if err := s.db.UpdateBucket(r.Context(), body); err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "bucket.update", "bucket", id, "ok", map[string]any{"ackMode": body.AckMode})
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeleteBucket(w http.ResponseWriter, r *http.Request, sess *Session) {
	id := r.PathValue("id")
	b, err := s.db.GetBucketByID(r.Context(), id)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", "Bucket not found")
		return
	}
	if err := s.db.DeleteBucket(r.Context(), id); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "delete_failed", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "bucket.delete", "bucket", b.Name, "ok", map[string]any{"objectCount": b.ObjectCount})
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRetentionPreview(w http.ResponseWriter, r *http.Request, _ *Session) {
	p, err := s.engine.PreviewRetention(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, p)
}

func (s *Server) handleRetentionApply(w http.ResponseWriter, r *http.Request, sess *Session) {
	p, err := s.engine.ApplyRetention(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "retention_failed", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "bucket.retention_apply", "bucket", p.BucketName, "ok", map[string]any{"affected": p.AffectedCount})
	writeAPIJSON(w, http.StatusOK, p)
}

func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request, _ *Session) {
	q := r.URL.Query()
	bucketID := q.Get("bucketId")
	prefix := q.Get("prefix")
	search := strings.ToLower(q.Get("search"))
	objs, err := s.db.ListObjects(r.Context(), bucketID, prefix, true)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	var filtered []types.ObjectSummary
	for _, o := range objs {
		if search != "" && !strings.Contains(strings.ToLower(o.Key), search) {
			continue
		}
		filtered = append(filtered, o)
	}
	if filtered == nil {
		filtered = []types.ObjectSummary{}
	}
	writeAPIJSON(w, http.StatusOK, filtered)
}

func (s *Server) handleDownloadFile(w http.ResponseWriter, r *http.Request, _ *Session) {
	bucket := r.URL.Query().Get("bucket")
	key := r.URL.Query().Get("key")
	rc, meta, _, _, err := s.engine.GetObject(r.Context(), bucket, key, -1, -1)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	defer func() { _ = rc.Close() }()
	baseName := filepath.Base(key)
	w.Header().Set("Content-Type", meta.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(meta.Size, 10))
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, strings.ReplaceAll(baseName, `"`, "_")))
	_, _ = io.CopyBuffer(w, rc, make([]byte, 256*1024))
}

func (s *Server) handleTrashFiles(w http.ResponseWriter, r *http.Request, sess *Session) {
	var body struct {
		Items []struct {
			Bucket string `json:"bucket"`
			Key    string `json:"key"`
		} `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "Invalid body")
		return
	}
	trashed := 0
	for _, it := range body.Items {
		if err := s.engine.DeleteObject(r.Context(), it.Bucket, it.Key); err == nil {
			trashed++
		}
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "files.trash", "objects", strconv.Itoa(trashed), "ok", nil)
	writeAPIJSON(w, http.StatusOK, map[string]any{"trashed": trashed})
}

func (s *Server) handleRestoreMissing(w http.ResponseWriter, r *http.Request, sess *Session) {
	objID := r.PathValue("objectId")
	if err := s.engine.RestoreMissingFromTrash(r.Context(), objID); err != nil {
		writeAPIError(w, http.StatusBadRequest, "restore_failed", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "file.restore_trash", "object", objID, "ok", nil)
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListTransfers(w http.ResponseWriter, r *http.Request, _ *Session) {
	activeOnly := r.URL.Query().Get("active") == "true"
	jobs, err := s.db.ListJobs(r.Context(), activeOnly, 100)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	for i := range jobs {
		if s.engine != nil {
			done, rate := s.engine.JobLiveProgress(jobs[i].ID)
			if done > jobs[i].BytesDone {
				jobs[i].BytesDone = done
			}
			jobs[i].RateBps = rate
		}
	}
	if jobs == nil {
		jobs = []types.TransferJob{}
	}
	writeAPIJSON(w, http.StatusOK, jobs)
}

func (s *Server) handleRetryTransfer(w http.ResponseWriter, r *http.Request, sess *Session) {
	id := r.PathValue("id")
	if err := s.db.RetryJobNow(r.Context(), id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "transfer.retry", "job", id, "ok", nil)
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCancelTransfer(w http.ResponseWriter, r *http.Request, sess *Session) {
	id := r.PathValue("id")
	if err := s.db.UpdateJobState(r.Context(), id, types.JobCancelled, 0, 0, "cancelled by owner"); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "cancel_failed", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "transfer.cancel", "job", id, "ok", nil)
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListKeys(w http.ResponseWriter, r *http.Request, _ *Session) {
	keys, err := s.db.ListAccessKeys(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if keys == nil {
		keys = []types.AccessKey{}
	}
	writeAPIJSON(w, http.StatusOK, keys)
}

func (s *Server) handleCreateKey(w http.ResponseWriter, r *http.Request, sess *Session) {
	var body struct {
		Name   string              `json:"name"`
		Grants []types.BucketGrant `json:"grants"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "Invalid body")
		return
	}
	key, secret, err := s.db.CreateAccessKey(r.Context(), s.kr, strings.TrimSpace(body.Name), body.Grants, "")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "create_failed", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "key.create", "access_key", key.AccessKeyID, "ok", map[string]any{"name": key.Name})
	writeAPIJSON(w, http.StatusCreated, map[string]any{"key": key, "secretKey": secret})
}

func (s *Server) handleUpdateKeyGrants(w http.ResponseWriter, r *http.Request, sess *Session) {
	id := r.PathValue("id")
	var body struct {
		Grants []types.BucketGrant `json:"grants"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "Invalid body")
		return
	}
	if err := s.db.UpdateAccessKeyGrants(r.Context(), id, body.Grants); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "update_failed", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "key.grants_update", "access_key", id, "ok", nil)
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRotateKey(w http.ResponseWriter, r *http.Request, sess *Session) {
	id := r.PathValue("id")
	all, _ := s.db.ListAccessKeys(r.Context())
	var old *types.AccessKey
	for i := range all {
		if all[i].ID == id {
			old = &all[i]
			break
		}
	}
	if old == nil {
		writeAPIError(w, http.StatusNotFound, "not_found", "Access key not found")
		return
	}
	newKey, secret, err := s.db.CreateAccessKey(r.Context(), s.kr, old.Name+" (rotated)", old.Grants, old.ID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "rotate_failed", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "key.rotate", "access_key", old.AccessKeyID, "ok", map[string]any{"newKey": newKey.AccessKeyID})
	writeAPIJSON(w, http.StatusCreated, map[string]any{"key": newKey, "secretKey": secret})
}

func (s *Server) handleRevokeKey(w http.ResponseWriter, r *http.Request, sess *Session) {
	id := r.PathValue("id")
	if err := s.db.RevokeAccessKey(r.Context(), id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", "Key not found or already revoked")
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "key.revoke", "access_key", id, "ok", nil)
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListActivity(w http.ResponseWriter, r *http.Request, _ *Session) {
	events, err := s.db.ListAudit(r.Context(), r.URL.Query().Get("filter"), 150)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if events == nil {
		events = []types.AuditEvent{}
	}
	writeAPIJSON(w, http.StatusOK, events)
}

func (s *Server) handleListIncidents(w http.ResponseWriter, r *http.Request, _ *Session) {
	openOnly := r.URL.Query().Get("open") == "true"
	incs, err := s.db.ListIncidents(r.Context(), openOnly, 100)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if incs == nil {
		incs = []types.Incident{}
	}
	writeAPIJSON(w, http.StatusOK, incs)
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request, _ *Session) {
	gCfg, _ := s.oauth.LoadGoogleConfig(r.Context())
	oCfg, _ := s.oauth.LoadOIDCConfig(r.Context())
	genJSON, _, _ := s.db.GetSetting(r.Context(), "general")
	var general map[string]any
	_ = json.Unmarshal([]byte(genJSON), &general)
	if general == nil {
		general = map[string]any{
			"historyRetentionDays": 90,
			"updateChannel":        "stable",
			"autoPatchUpdates":     true,
			"globalQuotaBytes":     0,
		}
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{
		"general": general,
		"google": map[string]any{
			"clientId":       gCfg.ClientID,
			"hasSecret":      gCfg.ClientSecret != "",
			"redirectUri":    gCfg.RedirectURI,
			"connected":      gCfg.RefreshToken != "",
			"connectedEmail": gCfg.ConnectedEmail,
			"connectedAt":    gCfg.ConnectedAt,
			"testingMode":    gCfg.TestingMode,
			"scope":          drive.DriveFileScope,
		},
		"oidc": map[string]any{
			"enabled":      oCfg.Enabled,
			"issuer":       oCfg.Issuer,
			"clientId":     oCfg.ClientID,
			"hasSecret":    oCfg.ClientSecret != "",
			"redirectUri":  oCfg.RedirectURI,
			"boundSubject": oCfg.BoundSubject,
			"displayName":  oCfg.DisplayName,
		},
		"s3Endpoint": s.advertisedS3Endpoint(r),
	})
}

func (s *Server) handleSaveGeneralSettings(w http.ResponseWriter, r *http.Request, sess *Session) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "Invalid body")
		return
	}
	raw, _ := json.Marshal(body)
	if err := s.db.SetSetting(r.Context(), "general", string(raw)); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	if q, ok := body["globalQuotaBytes"].(float64); ok && s.engine != nil {
		if q < 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_quota", "globalQuotaBytes must be >= 0")
			return
		}
		s.engine.SetGlobalQuota(int64(q))
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "settings.general_update", "settings", "general", "ok", nil)
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSaveGoogleOAuth(w http.ResponseWriter, r *http.Request, sess *Session) {
	var body GoogleOAuthConfig
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "Invalid body")
		return
	}
	existing, _ := s.oauth.LoadGoogleConfig(r.Context())
	if body.ClientSecret == "" {
		body.ClientSecret = existing.ClientSecret
	}
	if body.RefreshToken == "" {
		body.RefreshToken = existing.RefreshToken
	}
	if body.ConnectedEmail == "" {
		body.ConnectedEmail = existing.ConnectedEmail
	}
	if body.ConnectedAt == nil {
		body.ConnectedAt = existing.ConnectedAt
	}
	body.RedirectURI = strings.TrimSpace(body.RedirectURI)
	warnings, valid := ValidateLANRedirectURI(body.RedirectURI)
	if !valid {
		writeAPIJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "valid": false, "warnings": warnings, "error": warnings[0]})
		return
	}
	if err := s.oauth.SaveGoogleConfig(r.Context(), body); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "settings.google_update", "oauth", "google", "ok", nil)
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "valid": valid, "warnings": warnings})
}

func (s *Server) handleValidateRedirectURI(w http.ResponseWriter, r *http.Request, _ *Session) {
	var body struct {
		RedirectURI string `json:"redirectUri"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	warnings, valid := ValidateLANRedirectURI(body.RedirectURI)
	writeAPIJSON(w, http.StatusOK, map[string]any{"valid": valid, "warnings": warnings})
}

func (s *Server) handleStartGoogleOAuth(w http.ResponseWriter, r *http.Request, _ *Session) {
	authURL, err := s.oauth.StartGoogleAuth(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "oauth_error", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"authUrl": authURL})
}

func (s *Server) handleSaveOIDC(w http.ResponseWriter, r *http.Request, sess *Session) {
	var body OIDCConfig
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "Invalid body")
		return
	}
	existing, _ := s.oauth.LoadOIDCConfig(r.Context())
	if body.ClientSecret == "" {
		body.ClientSecret = existing.ClientSecret
	}
	if err := s.oauth.SaveOIDCConfig(r.Context(), body); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	if body.BoundSubject != "" && body.Issuer != "" {
		_ = s.auth.BindOIDC(r.Context(), sess.UserID, body.Issuer, body.BoundSubject)
	} else {
		_ = s.auth.BindOIDC(r.Context(), sess.UserID, "", "")
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "settings.oidc_update", "auth", "oidc", "ok", map[string]any{"enabled": body.Enabled})
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleGetTLS(w http.ResponseWriter, _ *http.Request, _ *Session) {
	st := TLSStatus{Enabled: false, Mode: "disabled"}
	if _, err := os.Stat(filepath.Join(s.tlsDir, "ca.crt")); err == nil {
		st.HasLocalCA = true
	}
	for _, candidate := range []struct {
		mode string
		path string
	}{
		{"custom", filepath.Join(s.tlsDir, "custom.crt")},
		{"local_ca", filepath.Join(s.tlsDir, "server.crt")},
	} {
		if dns, ips, notAfter, days, err := InspectCert(candidate.path); err == nil {
			st.Enabled = true
			st.Mode = candidate.mode
			st.DNSNames = dns
			st.IPAddresses = ips
			st.NotAfter = &notAfter
			st.DaysLeft = days
			if days < 30 {
				st.Warning = fmt.Sprintf("Certificate expires in %d days; renew soon.", days)
			}
			break
		}
	}
	writeAPIJSON(w, http.StatusOK, st)
}

func (s *Server) handleGenerateTLS(w http.ResponseWriter, r *http.Request, sess *Session) {
	var body struct {
		DNSNames []string `json:"dnsNames"`
		IPs      []string `json:"ipAddresses"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	_, _, _, err := GenerateLocalCAAndLeaf(s.tlsDir, body.DNSNames, body.IPs)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "tls_failed", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "settings.tls_generate", "tls", "local_ca", "ok", nil)
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "caDownloadUrl": "/api/network/ca.pem", "note": "Restart Havnbyte to bind the new TLS certificate."})
}

func (s *Server) handleUploadCustomTLS(w http.ResponseWriter, r *http.Request, sess *Session) {
	var body struct {
		CertPEM string `json:"certPem"`
		KeyPEM  string `json:"keyPem"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "Invalid body")
		return
	}
	if _, _, err := ValidateAndSaveCustomTLS(s.tlsDir, []byte(body.CertPEM), []byte(body.KeyPEM)); err != nil {
		writeAPIError(w, http.StatusBadRequest, "tls_invalid", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "settings.tls_upload", "tls", "custom", "ok", nil)
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "note": "Restart Havnbyte to apply the uploaded TLS certificate."})
}

func (s *Server) handleExportConfig(w http.ResponseWriter, r *http.Request, sess *Session) {
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "Invalid body")
		return
	}
	archive, err := ExportConfig(r.Context(), s.db, s.kr, body.Password)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "export_failed", err.Error())
		return
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "config.export", "export", "encrypted", "ok", nil)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="havnbyte-config.hbe"`)
	_, _ = w.Write(archive)
}

func (s *Server) handleImportConfig(w http.ResponseWriter, r *http.Request, sess *Session) {
	if err := r.ParseMultipartForm(16 * 1024 * 1024); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_form", "Expected multipart upload with password and file")
		return
	}
	pw := r.FormValue("password")
	f, _, err := r.FormFile("file")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "missing_file", "Export archive file required")
		return
	}
	defer func() { _ = f.Close() }()
	archive, err := io.ReadAll(io.LimitReader(f, 16*1024*1024))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "read_failed", err.Error())
		return
	}
	bundle, err := ImportConfig(r.Context(), s.db, s.kr, pw, archive)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "import_failed", err.Error())
		return
	}
	// The archive may carry a Drive authorization: use it now instead of after the next restart.
	s.oauth.forgetAccessToken()
	if cfg, cfgErr := s.oauth.LoadGoogleConfig(r.Context()); cfgErr == nil && cfg.RefreshToken != "" && s.engine != nil {
		s.engine.SetDriveAdapter(r.Context(), google.NewClient(google.Options{TokenProvider: s.oauth.TokenProvider}))
	}
	s.db.RecordAudit(r.Context(), "owner", sess.Username, "config.import", "export", "encrypted", "ok", map[string]any{"buckets": len(bundle.Buckets)})
	writeAPIJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"buckets":    len(bundle.Buckets),
		"accessKeys": len(bundle.AccessKeys),
		"warning":    bundle.Warning,
	})
}

func (s *Server) handleDiscover(w http.ResponseWriter, r *http.Request, sess *Session) {
	var body struct {
		DryRun bool `json:"dryRun"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	rep, err := s.engine.DiscoverFromDrive(r.Context(), body.DryRun)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "discover_failed", err.Error())
		return
	}
	if !body.DryRun {
		s.db.RecordAudit(r.Context(), "owner", sess.Username, "recovery.discover", "drive", "root", "ok", map[string]any{"imported": rep.ObjectsImported})
	}
	writeAPIJSON(w, http.StatusOK, rep)
}

func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request, _ *Session) {
	n, err := s.engine.ReconcileMissingFiles(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, "reconcile_error", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"missingCount": n})
}

func (s *Server) handleDiagnostics(w http.ResponseWriter, r *http.Request, _ *Session) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	dbErr := s.db.QuickCheck(r.Context())
	dbStatus := "ok"
	if dbErr != nil {
		dbStatus = RedactString(dbErr.Error())
	}
	cacheStatus := "ok"
	if s.staging != nil {
		if err := s.staging.CheckMount(); err != nil {
			cacheStatus = RedactString(err.Error())
		}
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{
		"version":       version.Version,
		"goVersion":     runtime.Version(),
		"os":            runtime.GOOS,
		"arch":          runtime.GOARCH,
		"allocMB":       m.Alloc / (1024 * 1024),
		"sysMB":         m.Sys / (1024 * 1024),
		"goroutines":    runtime.NumGoroutine(),
		"dbIntegrity":   dbStatus,
		"cacheMount":    cacheStatus,
		"uptimeSeconds": int64(time.Since(s.startedAt).Seconds()),
	})
}

// Ops hook endpoints.
func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIJSON(w, http.StatusOK, []any{})
		return
	}
	res, err := s.ops.ListNotificationChannels(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "ops_error", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, res)
}

func (s *Server) handleSaveNotification(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIError(w, http.StatusNotImplemented, "ops_unavailable", "Operations service unavailable")
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	res, err := s.ops.SaveNotificationChannel(r.Context(), raw)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "save_failed", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeleteNotification(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIError(w, http.StatusNotImplemented, "ops_unavailable", "Operations service unavailable")
		return
	}
	if err := s.ops.DeleteNotificationChannel(r.Context(), r.PathValue("id")); err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTestNotification(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIError(w, http.StatusNotImplemented, "ops_unavailable", "Operations service unavailable")
		return
	}
	if err := s.ops.TestNotificationChannel(r.Context(), r.PathValue("id")); err != nil {
		writeAPIError(w, http.StatusBadRequest, "test_failed", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListReports(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIJSON(w, http.StatusOK, []any{})
		return
	}
	res, err := s.ops.ListReportSchedules(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "ops_error", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, res)
}

func (s *Server) handleSaveReport(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIError(w, http.StatusNotImplemented, "ops_unavailable", "Operations service unavailable")
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	res, err := s.ops.SaveReportSchedule(r.Context(), raw)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "save_failed", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeleteReport(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIError(w, http.StatusNotImplemented, "ops_unavailable", "Operations service unavailable")
		return
	}
	if err := s.ops.DeleteReportSchedule(r.Context(), r.PathValue("id")); err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePreviewReport(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIError(w, http.StatusNotImplemented, "ops_unavailable", "Operations service unavailable")
		return
	}
	res, err := s.ops.PreviewReport(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "preview_failed", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, res)
}

func (s *Server) handleTestReport(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIError(w, http.StatusNotImplemented, "ops_unavailable", "Operations service unavailable")
		return
	}
	if err := s.ops.TestReport(r.Context(), r.PathValue("id")); err != nil {
		writeAPIError(w, http.StatusBadRequest, "test_failed", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListSchedules(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIJSON(w, http.StatusOK, []any{})
		return
	}
	res, err := s.ops.ListBandwidthSchedules(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "ops_error", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, res)
}

func (s *Server) handleSaveSchedule(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIError(w, http.StatusNotImplemented, "ops_unavailable", "Operations service unavailable")
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	res, err := s.ops.SaveBandwidthSchedule(r.Context(), raw)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "save_failed", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeleteSchedule(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIError(w, http.StatusNotImplemented, "ops_unavailable", "Operations service unavailable")
		return
	}
	if err := s.ops.DeleteBandwidthSchedule(r.Context(), r.PathValue("id")); err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListHistory(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIJSON(w, http.StatusOK, []any{})
		return
	}
	gran := r.URL.Query().Get("granularity")
	if gran == "" {
		gran = "minute"
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 60
	}
	res, err := s.ops.ListHistory(r.Context(), gran, limit)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "ops_error", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetForecast(w http.ResponseWriter, r *http.Request, _ *Session) {
	if s.ops == nil {
		writeAPIJSON(w, http.StatusOK, map[string]any{"status": "insufficient_history"})
		return
	}
	res, err := s.ops.GetForecast(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "ops_error", err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, res)
}

func urlQuery(s string) string {
	return url.QueryEscape(RedactString(s))
}

// Helper to suppress unused import warning if errors changes later.
var _ = errors.New
