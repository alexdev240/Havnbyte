package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/smtp"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/drive"
	"github.com/alexdev240/havnbyte/internal/staging"
	"github.com/alexdev240/havnbyte/internal/transfer"
	"github.com/alexdev240/havnbyte/internal/types"
)

// Service implements scheduling, notifications (Discord & SMTP), reports,
// history rollups, storage growth forecasting, and conservative self-healing.
type Service struct {
	db      *catalog.DB
	kr      *crypto.Keyring
	staging *staging.Store
	engine  *transfer.Engine
	driveFn func() drive.Adapter
	client  *http.Client
	nowFn   func() time.Time

	lastUpBytes   int64
	lastDownBytes int64
	lastSampleAt  time.Time
}

type Options struct {
	DB      *catalog.DB
	Keyring *crypto.Keyring
	Staging *staging.Store
	Engine  *transfer.Engine
	DriveFn func() drive.Adapter
	Clock   func() time.Time
}

func NewService(opts Options) *Service {
	nowFn := opts.Clock
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Service{
		db:      opts.DB,
		kr:      opts.Keyring,
		staging: opts.Staging,
		engine:  opts.Engine,
		driveFn: opts.DriveFn,
		client:  &http.Client{Timeout: 15 * time.Second},
		nowFn:   nowFn,
	}
}

// Run starts the background operations loop until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	// Run initial schedule evaluation immediately.
	s.Tick(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Tick(ctx)
		}
	}
}

// Tick executes one deterministic operations cycle (easy to call directly from tests).
func (s *Service) Tick(ctx context.Context) {
	now := s.nowFn()
	s.ApplyActiveSchedule(ctx, now)
	s.SampleUsage(ctx, now)
	s.RollupAndPruneHistory(ctx, now)
	s.CheckBucketInactivity(ctx, now)
	s.ProcessDueReports(ctx, now)
	s.SelfHeal(ctx, now)
}

// === Bandwidth & Concurrency Schedules ===

type BandwidthSchedule struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Enabled          bool   `json:"enabled"`
	Timezone         string `json:"timezone"`
	StartHour        int    `json:"startHour"`
	StartMinute      int    `json:"startMinute"`
	EndHour          int    `json:"endHour"`
	EndMinute        int    `json:"endMinute"`
	DaysMask         int    `json:"daysMask"` // bit 0=Sun .. bit 6=Sat
	UploadLimitBps   int64  `json:"uploadLimitBps"`
	DownloadLimitBps int64  `json:"downloadLimitBps"`
	MaxConcurrency   int    `json:"maxConcurrency"`
	Priority         int    `json:"priority"`
}

// EvaluateSchedule returns the active schedule matching now (timezone & DST-aware).
func (s *Service) EvaluateSchedule(ctx context.Context, now time.Time) *BandwidthSchedule {
	rows, err := s.db.SQL().QueryContext(ctx, `
		SELECT id, name, enabled, timezone, start_hour, start_minute, end_hour, end_minute,
			days_mask, upload_limit_bps, download_limit_bps, max_concurrency, priority
		FROM bandwidth_schedules WHERE enabled = 1 ORDER BY priority DESC;
	`)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var sc BandwidthSchedule
		var en int
		if err := rows.Scan(&sc.ID, &sc.Name, &en, &sc.Timezone, &sc.StartHour, &sc.StartMinute,
			&sc.EndHour, &sc.EndMinute, &sc.DaysMask, &sc.UploadLimitBps, &sc.DownloadLimitBps,
			&sc.MaxConcurrency, &sc.Priority); err != nil {
			continue
		}
		sc.Enabled = en != 0
		if scheduleMatchesTime(sc, now) {
			return &sc
		}
	}
	return nil
}

func scheduleMatchesTime(sc BandwidthSchedule, now time.Time) bool {
	loc, err := time.LoadLocation(sc.Timezone)
	if err != nil {
		loc = time.UTC
	}
	local := now.In(loc)
	dayBit := 1 << int(local.Weekday())
	if sc.DaysMask&dayBit == 0 {
		return false
	}
	curMin := local.Hour()*60 + local.Minute()
	startMin := sc.StartHour*60 + sc.StartMinute
	endMin := sc.EndHour*60 + sc.EndMinute
	if startMin == endMin {
		return true // full day
	}
	if startMin < endMin {
		return curMin >= startMin && curMin < endMin
	}
	// Overnight window (e.g. 22:00 -> 06:00).
	return curMin >= startMin || curMin < endMin
}

func (s *Service) ApplyActiveSchedule(ctx context.Context, now time.Time) {
	if s.engine == nil {
		return
	}
	if sc := s.EvaluateSchedule(ctx, now); sc != nil {
		s.engine.SetRateLimits(sc.UploadLimitBps, sc.DownloadLimitBps)
	} else {
		s.engine.SetRateLimits(0, 0)
	}
}

func (s *Service) ListBandwidthSchedules(ctx context.Context) ([]map[string]any, error) {
	rows, err := s.db.SQL().QueryContext(ctx, `
		SELECT id, name, enabled, timezone, start_hour, start_minute, end_hour, end_minute,
			days_mask, upload_limit_bps, download_limit_bps, max_concurrency, priority
		FROM bandwidth_schedules ORDER BY priority DESC, name ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []map[string]any{}
	for rows.Next() {
		var sc BandwidthSchedule
		var en int
		if err := rows.Scan(&sc.ID, &sc.Name, &en, &sc.Timezone, &sc.StartHour, &sc.StartMinute,
			&sc.EndHour, &sc.EndMinute, &sc.DaysMask, &sc.UploadLimitBps, &sc.DownloadLimitBps,
			&sc.MaxConcurrency, &sc.Priority); err != nil {
			continue
		}
		sc.Enabled = en != 0
		out = append(out, structToMap(sc))
	}
	return out, nil
}

func (s *Service) SaveBandwidthSchedule(ctx context.Context, body json.RawMessage) (map[string]any, error) {
	var sc BandwidthSchedule
	if err := json.Unmarshal(body, &sc); err != nil {
		return nil, err
	}
	if sc.ID == "" {
		r, _ := crypto.RandomHex(6)
		sc.ID = "sch_" + r
	}
	if sc.Timezone == "" {
		sc.Timezone = "UTC"
	}
	if _, err := time.LoadLocation(sc.Timezone); err != nil {
		return nil, fmt.Errorf("invalid timezone %q", sc.Timezone)
	}
	if sc.DaysMask == 0 {
		sc.DaysMask = 127
	}
	if sc.MaxConcurrency <= 0 {
		sc.MaxConcurrency = 2
	}
	now := s.nowFn().Unix()
	en := 0
	if sc.Enabled {
		en = 1
	}
	_, err := s.db.SQL().ExecContext(ctx, `
		INSERT INTO bandwidth_schedules (id, name, enabled, timezone, start_hour, start_minute, end_hour, end_minute,
			days_mask, upload_limit_bps, download_limit_bps, max_concurrency, priority, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name, enabled=excluded.enabled, timezone=excluded.timezone,
			start_hour=excluded.start_hour, start_minute=excluded.start_minute,
			end_hour=excluded.end_hour, end_minute=excluded.end_minute,
			days_mask=excluded.days_mask, upload_limit_bps=excluded.upload_limit_bps,
			download_limit_bps=excluded.download_limit_bps, max_concurrency=excluded.max_concurrency,
			priority=excluded.priority, updated_at=excluded.updated_at;
	`, sc.ID, sc.Name, en, sc.Timezone, sc.StartHour, sc.StartMinute, sc.EndHour, sc.EndMinute,
		sc.DaysMask, sc.UploadLimitBps, sc.DownloadLimitBps, sc.MaxConcurrency, sc.Priority, now, now)
	if err != nil {
		return nil, err
	}
	s.ApplyActiveSchedule(ctx, s.nowFn())
	return structToMap(sc), nil
}

func (s *Service) DeleteBandwidthSchedule(ctx context.Context, id string) error {
	res, err := s.db.SQL().ExecContext(ctx, "DELETE FROM bandwidth_schedules WHERE id = ?;", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return types.ErrNotFound
	}
	s.ApplyActiveSchedule(ctx, s.nowFn())
	return nil
}

// === Notifications (Discord webhook & SMTP only) ===

type NotificationChannel struct {
	ID      string         `json:"id"`
	Kind    string         `json:"kind"` // "discord" or "smtp"
	Name    string         `json:"name"`
	Events  []string       `json:"events"`
	Enabled bool           `json:"enabled"`
	Config  map[string]any `json:"config,omitempty"`
}

func (s *Service) ListNotificationChannels(ctx context.Context) ([]map[string]any, error) {
	rows, err := s.db.SQL().QueryContext(ctx, `
		SELECT id, kind, name, events_json, enabled FROM notification_channels ORDER BY name ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []map[string]any{}
	for rows.Next() {
		var id, kind, name, evJSON string
		var en int
		if err := rows.Scan(&id, &kind, &name, &evJSON, &en); err != nil {
			continue
		}
		var events []string
		_ = json.Unmarshal([]byte(evJSON), &events)
		out = append(out, map[string]any{
			"id": id, "kind": kind, "name": name, "events": events, "enabled": en != 0,
		})
	}
	return out, nil
}

func (s *Service) SaveNotificationChannel(ctx context.Context, body json.RawMessage) (map[string]any, error) {
	var ch NotificationChannel
	if err := json.Unmarshal(body, &ch); err != nil {
		return nil, err
	}
	if ch.Kind != "discord" && ch.Kind != "smtp" {
		return nil, fmt.Errorf("channel kind must be discord or smtp")
	}
	if ch.Name == "" {
		return nil, fmt.Errorf("channel name required")
	}
	if ch.ID == "" {
		r, _ := crypto.RandomHex(6)
		ch.ID = "ntf_" + r
	}
	cfgRaw, _ := json.Marshal(ch.Config)
	enc, err := s.kr.Seal(cfgRaw, []byte("notify:"+ch.ID))
	if err != nil {
		return nil, err
	}
	evRaw, _ := json.Marshal(ch.Events)
	now := s.nowFn().Unix()
	en := 0
	if ch.Enabled {
		en = 1
	}
	_, err = s.db.SQL().ExecContext(ctx, `
		INSERT INTO notification_channels (id, kind, name, config_enc, events_json, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			kind=excluded.kind, name=excluded.name, config_enc=excluded.config_enc,
			events_json=excluded.events_json, enabled=excluded.enabled, updated_at=excluded.updated_at;
	`, ch.ID, ch.Kind, ch.Name, enc, string(evRaw), en, now, now)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": ch.ID, "kind": ch.Kind, "name": ch.Name, "events": ch.Events, "enabled": ch.Enabled}, nil
}

func (s *Service) DeleteNotificationChannel(ctx context.Context, id string) error {
	res, err := s.db.SQL().ExecContext(ctx, "DELETE FROM notification_channels WHERE id = ?;", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return types.ErrNotFound
	}
	return nil
}

func (s *Service) TestNotificationChannel(ctx context.Context, id string) error {
	return s.dispatchToChannel(ctx, id, "Havnbyte test notification", "Your Havnbyte notification channel is configured and working.")
}

// NotifyIncident fans out a deduplicated incident transition (opened/resolved) to matching enabled channels.
func (s *Service) NotifyIncident(ctx context.Context, transition string, inc *types.Incident) {
	if inc == nil {
		return
	}
	rows, err := s.db.SQL().QueryContext(ctx, "SELECT id, events_json FROM notification_channels WHERE enabled = 1;")
	if err != nil {
		return
	}
	type target struct {
		id     string
		events []string
	}
	var targets []target
	for rows.Next() {
		var id, evJSON string
		if err := rows.Scan(&id, &evJSON); err == nil {
			var evs []string
			_ = json.Unmarshal([]byte(evJSON), &evs)
			targets = append(targets, target{id: id, events: evs})
		}
	}
	_ = rows.Close()

	eventKey := inc.Category
	if transition == "resolved" {
		eventKey = "recovery"
	}
	title := fmt.Sprintf("[%s] %s", strings.ToUpper(transition), inc.Title)
	for _, t := range targets {
		if len(t.events) > 0 && !contains(t.events, eventKey) && !contains(t.events, inc.Category) && !contains(t.events, "all") {
			continue
		}
		_ = s.dispatchToChannel(ctx, t.id, title, inc.Detail)
	}
}

func (s *Service) dispatchToChannel(ctx context.Context, id, title, message string) error {
	var kind string
	var enc []byte
	if err := s.db.SQL().QueryRowContext(ctx, "SELECT kind, config_enc FROM notification_channels WHERE id = ?;", id).Scan(&kind, &enc); err != nil {
		return types.ErrNotFound
	}
	plain, err := s.kr.Open(enc, []byte("notify:"+id))
	if err != nil {
		return err
	}
	var cfg map[string]any
	if err := json.Unmarshal(plain, &cfg); err != nil {
		return err
	}

	switch kind {
	case "discord":
		webhook, _ := cfg["webhookUrl"].(string)
		if webhook == "" {
			return fmt.Errorf("missing Discord webhookUrl")
		}
		payload, _ := json.Marshal(map[string]any{
			"username": "Havnbyte",
			"embeds": []map[string]any{{
				"title":       title,
				"description": message,
				"color":       0x4F46E5,
				"timestamp":   s.nowFn().UTC().Format(time.RFC3339),
			}},
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhook, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := s.client.Do(req)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("discord webhook returned HTTP %d", resp.StatusCode)
		}
		return nil

	case "smtp":
		host, _ := cfg["host"].(string)
		portF, _ := cfg["port"].(float64)
		port := int(portF)
		if port == 0 {
			port = 587
		}
		from, _ := cfg["from"].(string)
		to, _ := cfg["to"].(string)
		user, _ := cfg["username"].(string)
		pass, _ := cfg["password"].(string)
		if host == "" || from == "" || to == "" {
			return fmt.Errorf("SMTP host, from, and to are required")
		}
		addr := fmt.Sprintf("%s:%d", host, port)
		var auth smtp.Auth
		if user != "" && pass != "" {
			auth = smtp.PlainAuth("", user, pass, host)
		}
		msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n",
			from, to, title, message)
		return smtp.SendMail(addr, auth, from, strings.Split(to, ","), []byte(msg))
	default:
		return fmt.Errorf("unsupported notification kind %q", kind)
	}
}

// === Scheduled Reports ===

type ReportSchedule struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Enabled    bool     `json:"enabled"`
	Cadence    string   `json:"cadence"` // daily, weekly, monthly
	Timezone   string   `json:"timezone"`
	SendHour   int      `json:"sendHour"`
	SendMinute int      `json:"sendMinute"`
	Weekday    int      `json:"weekday"`
	DayOfMonth int      `json:"dayOfMonth"`
	RangeDays  int      `json:"rangeDays"`
	Sections   []string `json:"sections"`
	ChannelIDs []string `json:"channelIds"`
	LastSentAt *int64   `json:"lastSentAt,omitempty"`
	NextRunAt  *int64   `json:"nextRunAt,omitempty"`
}

func (s *Service) ListReportSchedules(ctx context.Context) ([]map[string]any, error) {
	rows, err := s.db.SQL().QueryContext(ctx, `
		SELECT id, name, enabled, cadence, timezone, send_hour, send_minute, weekday, day_of_month,
			range_days, sections_json, channel_ids_json, last_sent_at, next_run_at
		FROM report_schedules ORDER BY name ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []map[string]any{}
	for rows.Next() {
		var r ReportSchedule
		var en int
		var secJ, chJ string
		var last, next *int64
		if err := rows.Scan(&r.ID, &r.Name, &en, &r.Cadence, &r.Timezone, &r.SendHour, &r.SendMinute,
			&r.Weekday, &r.DayOfMonth, &r.RangeDays, &secJ, &chJ, &last, &next); err != nil {
			continue
		}
		r.Enabled = en != 0
		_ = json.Unmarshal([]byte(secJ), &r.Sections)
		_ = json.Unmarshal([]byte(chJ), &r.ChannelIDs)
		r.LastSentAt = last
		r.NextRunAt = next
		out = append(out, structToMap(r))
	}
	return out, nil
}

func (s *Service) SaveReportSchedule(ctx context.Context, body json.RawMessage) (map[string]any, error) {
	var r ReportSchedule
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, err
	}
	if r.ID == "" {
		id, _ := crypto.RandomHex(6)
		r.ID = "rpt_" + id
	}
	if r.Cadence == "" {
		r.Cadence = "weekly"
	}
	if r.Timezone == "" {
		r.Timezone = "UTC"
	}
	if r.RangeDays <= 0 {
		r.RangeDays = 7
	}
	next := computeNextReportRun(r, s.nowFn())
	r.NextRunAt = &next
	secJ, _ := json.Marshal(r.Sections)
	chJ, _ := json.Marshal(r.ChannelIDs)
	en := 0
	if r.Enabled {
		en = 1
	}
	now := s.nowFn().Unix()
	_, err := s.db.SQL().ExecContext(ctx, `
		INSERT INTO report_schedules (id, name, enabled, cadence, timezone, send_hour, send_minute, weekday, day_of_month,
			range_days, sections_json, channel_ids_json, next_run_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name, enabled=excluded.enabled, cadence=excluded.cadence, timezone=excluded.timezone,
			send_hour=excluded.send_hour, send_minute=excluded.send_minute, weekday=excluded.weekday,
			day_of_month=excluded.day_of_month, range_days=excluded.range_days,
			sections_json=excluded.sections_json, channel_ids_json=excluded.channel_ids_json,
			next_run_at=excluded.next_run_at, updated_at=excluded.updated_at;
	`, r.ID, r.Name, en, r.Cadence, r.Timezone, r.SendHour, r.SendMinute, r.Weekday, r.DayOfMonth,
		r.RangeDays, string(secJ), string(chJ), next, now, now)
	if err != nil {
		return nil, err
	}
	return structToMap(r), nil
}

func (s *Service) DeleteReportSchedule(ctx context.Context, id string) error {
	_, err := s.db.SQL().ExecContext(ctx, "DELETE FROM report_schedules WHERE id = ?;", id)
	return err
}

func (s *Service) PreviewReport(ctx context.Context, id string) (map[string]any, error) {
	buckets, _ := s.db.ListBuckets(ctx)
	incs, _ := s.db.ListIncidents(ctx, true, 20)
	forecast, _ := s.GetForecast(ctx)
	var b strings.Builder
	b.WriteString("Havnbyte Backup Summary\n")
	b.WriteString("=======================\n")
	for _, bk := range buckets {
		fmt.Fprintf(&b, "- %s: %d objects, %d bytes (pending: %d, mode: %s)\n", bk.Name, bk.ObjectCount, bk.UsedBytes, bk.PendingCount, bk.AckMode)
	}
	fmt.Fprintf(&b, "Open incidents: %d\n", len(incs))
	if st, ok := forecast["status"].(string); ok {
		fmt.Fprintf(&b, "Storage forecast: %s\n", st)
	}
	return map[string]any{
		"id":      id,
		"subject": "Havnbyte Backup Report",
		"body":    b.String(),
	}, nil
}

func (s *Service) TestReport(ctx context.Context, id string) error {
	var chJ string
	if err := s.db.SQL().QueryRowContext(ctx, "SELECT channel_ids_json FROM report_schedules WHERE id = ?;", id).Scan(&chJ); err != nil {
		return types.ErrNotFound
	}
	var ids []string
	_ = json.Unmarshal([]byte(chJ), &ids)
	preview, _ := s.PreviewReport(ctx, id)
	body, _ := preview["body"].(string)
	for _, cid := range ids {
		if err := s.dispatchToChannel(ctx, cid, "Havnbyte Backup Report (Test)", body); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) ProcessDueReports(ctx context.Context, now time.Time) {
	rows, err := s.db.SQL().QueryContext(ctx, `
		SELECT id, name, cadence, timezone, send_hour, send_minute, weekday, day_of_month, channel_ids_json
		FROM report_schedules WHERE enabled = 1 AND next_run_at IS NOT NULL AND next_run_at <= ?;
	`, now.Unix())
	if err != nil {
		return
	}
	type due struct {
		r   ReportSchedule
		ids []string
	}
	var dues []due
	for rows.Next() {
		var d due
		var chJ string
		if err := rows.Scan(&d.r.ID, &d.r.Name, &d.r.Cadence, &d.r.Timezone, &d.r.SendHour, &d.r.SendMinute, &d.r.Weekday, &d.r.DayOfMonth, &chJ); err == nil {
			_ = json.Unmarshal([]byte(chJ), &d.ids)
			dues = append(dues, d)
		}
	}
	_ = rows.Close()

	for _, d := range dues {
		preview, _ := s.PreviewReport(ctx, d.r.ID)
		body, _ := preview["body"].(string)
		for _, cid := range d.ids {
			_ = s.dispatchToChannel(ctx, cid, "Havnbyte Report: "+d.r.Name, body)
		}
		next := computeNextReportRun(d.r, now.Add(time.Minute))
		_, _ = s.db.SQL().ExecContext(ctx, "UPDATE report_schedules SET last_sent_at = ?, next_run_at = ? WHERE id = ?;", now.Unix(), next, d.r.ID)
	}
}

func computeNextReportRun(r ReportSchedule, after time.Time) int64 {
	loc, err := time.LoadLocation(r.Timezone)
	if err != nil {
		loc = time.UTC
	}
	cur := after.In(loc)
	candidate := time.Date(cur.Year(), cur.Month(), cur.Day(), r.SendHour, r.SendMinute, 0, 0, loc)
	if !candidate.After(cur) {
		candidate = candidate.AddDate(0, 0, 1)
	}
	switch r.Cadence {
	case "weekly":
		for int(candidate.Weekday()) != r.Weekday {
			candidate = candidate.AddDate(0, 0, 1)
		}
	case "monthly":
		day := r.DayOfMonth
		if day < 1 || day > 28 {
			day = 1
		}
		candidate = time.Date(candidate.Year(), candidate.Month(), day, r.SendHour, r.SendMinute, 0, 0, loc)
		if !candidate.After(cur) {
			candidate = candidate.AddDate(0, 1, 0)
		}
	}
	return candidate.Unix()
}

// === History Sampling, Rollups & Growth Forecasting ===

func (s *Service) SampleUsage(ctx context.Context, now time.Time) {
	var upBps, downBps int64
	if s.engine != nil {
		up, down := s.engine.Counters()
		if !s.lastSampleAt.IsZero() {
			dt := now.Sub(s.lastSampleAt).Seconds()
			if dt >= 1 {
				if up >= s.lastUpBytes {
					upBps = int64(float64(up-s.lastUpBytes) / dt)
				}
				if down >= s.lastDownBytes {
					downBps = int64(float64(down-s.lastDownBytes) / dt)
				}
			}
		}
		s.lastUpBytes, s.lastDownBytes, s.lastSampleAt = up, down, now
	}
	buckets, _ := s.db.ListBuckets(ctx)
	var managed int64
	for _, b := range buckets {
		managed += b.UsedBytes
	}
	var cacheUsed, cacheTotal int64
	if s.staging != nil {
		cacheTotal, _, _, _, _ = s.staging.Stats()
	}
	cacheUsed, _, _ = s.db.SumStagedBytes(ctx)
	var driveUsed, driveTotal int64
	_ = s.db.SQL().QueryRowContext(ctx, "SELECT storage_used_bytes, storage_limit_bytes FROM drive_sync_state WHERE id = 1;").Scan(&driveUsed, &driveTotal)

	jobs, _ := s.db.ListJobs(ctx, true, 200)
	var pending, failed int64
	for _, j := range jobs {
		if j.State == types.JobFailed {
			failed++
		} else {
			pending++
		}
	}
	_, _ = s.db.SQL().ExecContext(ctx, `
		INSERT INTO usage_samples (ts, granularity, upload_bps, download_bps, drive_used_bytes, drive_total_bytes, managed_bytes, cache_used_bytes, cache_total_bytes, pending_jobs, failed_jobs)
		VALUES (?, 'minute', ?, ?, ?, ?, ?, ?, ?, ?, ?);
	`, now.Unix(), upBps, downBps, driveUsed, driveTotal, managed, cacheUsed, cacheTotal, pending, failed)
}

func (s *Service) RollupAndPruneHistory(ctx context.Context, now time.Time) {
	// Roll minute samples older than 24h into hour buckets, keeping 30 days of hourly and 365 days of daily.
	hourCutoff := now.Add(-24 * time.Hour).Unix()
	_, _ = s.db.SQL().ExecContext(ctx, `
		INSERT INTO usage_samples (ts, granularity, upload_bps, download_bps, drive_used_bytes, drive_total_bytes, managed_bytes, cache_used_bytes, cache_total_bytes, pending_jobs, failed_jobs)
		SELECT (ts/3600)*3600, 'hour', AVG(upload_bps), AVG(download_bps), MAX(drive_used_bytes), MAX(drive_total_bytes), MAX(managed_bytes), MAX(cache_used_bytes), MAX(cache_total_bytes), MAX(pending_jobs), MAX(failed_jobs)
		FROM usage_samples WHERE granularity = 'minute' AND ts < ? GROUP BY ts/3600;
	`, hourCutoff)
	_, _ = s.db.SQL().ExecContext(ctx, "DELETE FROM usage_samples WHERE granularity = 'minute' AND ts < ?;", hourCutoff)

	dayCutoff := now.Add(-30 * 24 * time.Hour).Unix()
	_, _ = s.db.SQL().ExecContext(ctx, `
		INSERT INTO usage_samples (ts, granularity, upload_bps, download_bps, drive_used_bytes, drive_total_bytes, managed_bytes, cache_used_bytes, cache_total_bytes, pending_jobs, failed_jobs)
		SELECT (ts/86400)*86400, 'day', AVG(upload_bps), AVG(download_bps), MAX(drive_used_bytes), MAX(drive_total_bytes), MAX(managed_bytes), MAX(cache_used_bytes), MAX(cache_total_bytes), MAX(pending_jobs), MAX(failed_jobs)
		FROM usage_samples WHERE granularity = 'hour' AND ts < ? GROUP BY ts/86400;
	`, dayCutoff)
	_, _ = s.db.SQL().ExecContext(ctx, "DELETE FROM usage_samples WHERE granularity = 'hour' AND ts < ?;", dayCutoff)

	pruneCutoff := now.Add(-365 * 24 * time.Hour).Unix()
	_, _ = s.db.SQL().ExecContext(ctx, "DELETE FROM usage_samples WHERE granularity = 'day' AND ts < ?;", pruneCutoff)
}

func (s *Service) ListHistory(ctx context.Context, granularity string, limit int) ([]map[string]any, error) {
	if granularity != "minute" && granularity != "hour" && granularity != "day" {
		granularity = "minute"
	}
	rows, err := s.db.SQL().QueryContext(ctx, `
		SELECT ts, upload_bps, download_bps, drive_used_bytes, drive_total_bytes, managed_bytes, cache_used_bytes, cache_total_bytes, pending_jobs, failed_jobs
		FROM usage_samples WHERE granularity = ? ORDER BY ts DESC LIMIT ?;
	`, granularity, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var rev []map[string]any
	for rows.Next() {
		var ts, up, down, du, dt, mb, cu, ct, pj, fj int64
		if err := rows.Scan(&ts, &up, &down, &du, &dt, &mb, &cu, &ct, &pj, &fj); err == nil {
			rev = append(rev, map[string]any{
				"ts": ts, "uploadBps": up, "downloadBps": down,
				"driveUsedBytes": du, "driveTotalBytes": dt, "managedBytes": mb,
				"cacheUsedBytes": cu, "cacheTotalBytes": ct, "pendingJobs": pj, "failedJobs": fj,
			})
		}
	}
	out := make([]map[string]any, len(rev))
	for i := range rev {
		out[i] = rev[len(rev)-1-i]
	}
	return out, nil
}

// GetForecast estimates days remaining until Drive limit is reached from historical growth.
// Explicitly returns "insufficient_history" or "stable" when a forecast is not meaningful.
func (s *Service) GetForecast(ctx context.Context) (map[string]any, error) {
	rows, err := s.db.SQL().QueryContext(ctx, `
		SELECT ts, managed_bytes, drive_used_bytes, drive_total_bytes FROM usage_samples
		ORDER BY ts ASC LIMIT 500;
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	type pt struct {
		ts, managed, used, total int64
	}
	var pts []pt
	for rows.Next() {
		var p pt
		if err := rows.Scan(&p.ts, &p.managed, &p.used, &p.total); err == nil {
			pts = append(pts, p)
		}
	}
	if len(pts) < 3 || pts[len(pts)-1].ts-pts[0].ts < 6*3600 {
		return map[string]any{"status": "insufficient_history", "sampleCount": len(pts)}, nil
	}
	first, last := pts[0], pts[len(pts)-1]
	days := float64(last.ts-first.ts) / 86400.0
	bytesPerDay := float64(last.managed-first.managed) / days
	if bytesPerDay <= 0 {
		return map[string]any{"status": "stable", "bytesPerDay": 0, "sampleCount": len(pts)}, nil
	}
	res := map[string]any{
		"status":      "growing",
		"bytesPerDay": int64(bytesPerDay),
		"sampleCount": len(pts),
	}
	if last.total > last.used {
		estDays := float64(last.total-last.used) / bytesPerDay
		res["estimatedDaysRemaining"] = int64(estDays)
	}
	return res, nil
}

// === Inactivity & Conservative Self-Healing ===

// CheckBucketInactivity tracks last_verified_backup_at ONLY (ignores probes and credentials).
func (s *Service) CheckBucketInactivity(ctx context.Context, now time.Time) {
	buckets, err := s.db.ListBuckets(ctx)
	if err != nil {
		return
	}
	for _, b := range buckets {
		if b.InactivitySeconds <= 0 {
			continue
		}
		fp := "inactivity:" + b.ID
		ref := b.CreatedAt
		if b.LastVerifiedBackupAt != nil && *b.LastVerifiedBackupAt > ref {
			ref = *b.LastVerifiedBackupAt
		}
		if now.Unix()-ref > b.InactivitySeconds {
			isNew, inc, _ := s.db.UpsertIncident(ctx, fp, "inactivity", "warning",
				fmt.Sprintf("No verified backup for %s", b.Name),
				fmt.Sprintf("Bucket %s has not completed a verified backup within its configured inactivity threshold.", b.Name),
				b.ID, "")
			if isNew {
				s.NotifyIncident(ctx, "opened", inc)
			}
		} else {
			if resolved, inc, _ := s.db.ResolveIncident(ctx, fp); resolved {
				s.NotifyIncident(ctx, "resolved", inc)
			}
		}
	}
}

func (s *Service) SelfHeal(ctx context.Context, now time.Time) {
	if err := s.db.QuickCheck(ctx); err != nil {
		isNew, inc, _ := s.db.UpsertIncident(ctx, "sqlite:integrity", "integrity", "critical",
			"SQLite integrity check failed", err.Error(), "", "")
		if isNew {
			s.NotifyIncident(ctx, "opened", inc)
		}
	}
	// Clean provably abandoned tmp/ files older than 24h.
	if s.staging != nil {
		tmpDir := filepath.Join(s.staging.Root(), "tmp")
		entries, err := os.ReadDir(tmpDir)
		if err == nil {
			cutoff := now.Add(-24 * time.Hour)
			for _, e := range entries {
				if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
					_ = os.Remove(filepath.Join(tmpDir, e.Name()))
				}
			}
		}
	}
	// Refresh Drive quota cache when connected.
	if s.driveFn != nil {
		if drv := s.driveFn(); drv != nil {
			if q, err := drv.GetQuota(ctx); err == nil {
				_, _ = s.db.SQL().ExecContext(ctx, `
					INSERT INTO drive_sync_state (id, account_email, storage_used_bytes, storage_limit_bytes, storage_trash_bytes, last_sync_at, last_error)
					VALUES (1, ?, ?, ?, ?, ?, '')
					ON CONFLICT(id) DO UPDATE SET account_email=excluded.account_email, storage_used_bytes=excluded.storage_used_bytes,
						storage_limit_bytes=excluded.storage_limit_bytes, storage_trash_bytes=excluded.storage_trash_bytes,
						last_sync_at=excluded.last_sync_at, last_error='';
				`, q.Email, q.UsedBytes, q.LimitBytes, q.UsageInTrash, now.Unix())
			}
		}
	}
}

func structToMap(v any) map[string]any {
	raw, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

func contains(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
