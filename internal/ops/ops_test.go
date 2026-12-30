package ops_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/ops"
	"github.com/alexdev240/havnbyte/internal/staging"
	"github.com/alexdev240/havnbyte/internal/types"
)

func TestSchedulesInactivityForecastAndNotificationDedup(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	kr, _ := crypto.LoadOrCreateKeyFile(filepath.Join(dir, "master.key"))
	db, err := catalog.Open(filepath.Join(dir, "havnbyte.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	stage, _ := staging.New(staging.Options{Root: filepath.Join(dir, "cache")})

	// Anchor fake clock near current wall time (at 22:30 UTC for overnight schedule check).
	base := time.Now().UTC().Truncate(24 * time.Hour)
	clock := base.Add(22*time.Hour + 30*time.Minute)
	svc := ops.NewService(ops.Options{
		DB: db, Keyring: kr, Staging: stage, Clock: func() time.Time { return clock },
	})

	// 1. Timezone-aware overnight bandwidth schedule.
	_, err = svc.SaveBandwidthSchedule(ctx, json.RawMessage(`{
		"name":"Nightly", "enabled":true, "timezone":"UTC",
		"startHour":22, "startMinute":0, "endHour":6, "endMinute":0,
		"daysMask":127, "uploadLimitBps":5000000, "downloadLimitBps":10000000, "maxConcurrency":2, "priority":1
	}`))
	if err != nil {
		t.Fatalf("SaveBandwidthSchedule: %v", err)
	}
	if sc := svc.EvaluateSchedule(ctx, clock); sc == nil || sc.UploadLimitBps != 5000000 {
		t.Fatalf("expected active overnight schedule at 22:30 UTC, got %+v", sc)
	}
	if sc := svc.EvaluateSchedule(ctx, base.Add(12*time.Hour)); sc != nil {
		t.Fatalf("expected no active schedule at 12:00 UTC, got %+v", sc)
	}

	// 2. Discord webhook delivery & deduplication (open notified once, resolve notified once).
	var webhookHits atomic.Int32
	wh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer wh.Close()

	ch, err := svc.SaveNotificationChannel(ctx, json.RawMessage(`{
		"kind":"discord", "name":"Alerts", "enabled":true, "events":["inactivity","recovery"],
		"config":{"webhookUrl":"`+wh.URL+`"}
	}`))
	if err != nil {
		t.Fatalf("SaveNotificationChannel: %v", err)
	}
	if err := svc.TestNotificationChannel(ctx, ch["id"].(string)); err != nil {
		t.Fatalf("TestNotificationChannel: %v", err)
	}
	if webhookHits.Load() != 1 {
		t.Fatalf("expected 1 webhook hit for test, got %d", webhookHits.Load())
	}

	bkt, _ := db.CreateBucket(ctx, types.Bucket{Name: "amp", InactivitySeconds: 3600})
	// Advance past bucket creation + inactivity threshold -> should trigger ONE inactivity alert.
	clock = time.Now().UTC().Add(2 * time.Hour)
	svc.CheckBucketInactivity(ctx, clock)
	svc.CheckBucketInactivity(ctx, clock.Add(5*time.Minute)) // repeat tick must NOT spam!
	if webhookHits.Load() != 2 {
		t.Fatalf("expected exactly 2 webhook hits (test + 1 deduped alert), got %d", webhookHits.Load())
	}
	// Mark verified backup -> resolves incident and sends ONE recovery alert.
	_ = db.MarkBucketVerifiedBackup(ctx, bkt.ID, clock.Unix())
	svc.CheckBucketInactivity(ctx, clock.Add(1*time.Minute))
	if webhookHits.Load() != 3 {
		t.Fatalf("expected 3 webhook hits (test + open + resolve), got %d", webhookHits.Load())
	}

	// 3. Storage growth forecast edge cases.
	f1, _ := svc.GetForecast(ctx)
	if f1["status"] != "insufficient_history" {
		t.Fatalf("expected insufficient_history, got %+v", f1)
	}
	baseTS := clock.Unix()
	for i := 0; i < 4; i++ {
		_, _ = db.SQL().ExecContext(ctx, `
			INSERT INTO usage_samples (ts, granularity, managed_bytes, drive_used_bytes, drive_total_bytes)
			VALUES (?, 'hour', ?, ?, ?);
		`, baseTS+int64(i*86400), int64((i+1)*1024*1024*1024), int64((i+1)*1024*1024*1024), int64(10*1024*1024*1024))
	}
	f2, _ := svc.GetForecast(ctx)
	if f2["status"] != "growing" || f2["estimatedDaysRemaining"].(int64) != 6 {
		t.Fatalf("expected growing ~6 days remaining, got %+v", f2)
	}

	// 4. Report preview works cleanly.
	preview, err := svc.PreviewReport(ctx, "test")
	if err != nil || preview["body"] == "" {
		t.Fatalf("PreviewReport failed: %+v err=%v", preview, err)
	}
}
