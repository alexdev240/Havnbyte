package transfer_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/drive"
	"github.com/alexdev240/havnbyte/internal/drive/fakedrive"
	"github.com/alexdev240/havnbyte/internal/drive/google"
	"github.com/alexdev240/havnbyte/internal/s3gw"
	"github.com/alexdev240/havnbyte/internal/staging"
	"github.com/alexdev240/havnbyte/internal/transfer"
	"github.com/alexdev240/havnbyte/internal/types"
)

type testEnv struct {
	t      *testing.T
	dir    string
	db     *catalog.DB
	kr     *crypto.Keyring
	stage  *staging.Store
	drvSrv *fakedrive.Server
	eng    *transfer.Engine
	s3Srv  *httptest.Server
	cancel context.CancelFunc
	done   chan struct{}
	ak     string
	sk     string
	bucket *types.Bucket
}

func newTestEnv(t *testing.T, ackMode types.AckMode, existingDrive *fakedrive.Server) *testEnv {
	t.Helper()
	dir := t.TempDir()
	kr, err := crypto.LoadOrCreateKeyFile(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("LoadOrCreateKeyFile: %v", err)
	}
	db, err := catalog.Open(filepath.Join(dir, "havnbyte.db"))
	if err != nil {
		t.Fatalf("catalog.Open: %v", err)
	}
	stage, err := staging.New(staging.Options{
		Root:         filepath.Join(dir, "cache"),
		ReserveBytes: 1024 * 1024,
		SpaceFn: func(string) (int64, int64, error) {
			return 100 * 1024 * 1024, 50 * 1024 * 1024, nil
		},
	})
	if err != nil {
		t.Fatalf("staging.New: %v", err)
	}
	drvSrv := existingDrive
	if drvSrv == nil {
		drvSrv = fakedrive.NewServer()
		t.Cleanup(drvSrv.Close)
	}
	drvClient := google.NewClient(google.Options{
		BaseURL:       drvSrv.URL(),
		TokenProvider: func(context.Context) (string, error) { return "tok", nil },
	})

	ctx := context.Background()
	bkt, err := db.CreateBucket(ctx, types.Bucket{Name: "amp", AckMode: ackMode, Region: "us-east-1"})
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	key, sk, err := db.CreateAccessKey(ctx, kr, "amp-key", []types.BucketGrant{
		{BucketID: bkt.ID, CanRead: true, CanWrite: true, CanDelete: true},
	}, "")
	if err != nil {
		t.Fatalf("CreateAccessKey: %v", err)
	}

	eng := transfer.NewEngine(transfer.Options{
		DB:               db,
		Keyring:          kr,
		Staging:          stage,
		Drive:            drvClient,
		ChunkSize:        256 * 1024,
		RemoteAckTimeout: 5 * time.Second,
		PollInterval:     30 * time.Millisecond,
		MaxConcurrency:   2,
		JobLease:         2 * time.Second,
	})
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		eng.Run(runCtx)
		close(done)
	}()

	s3Srv := httptest.NewServer(s3gw.NewServer(eng, s3gw.Options{Region: "us-east-1"}))
	t.Cleanup(func() {
		s3Srv.Close()
		cancel()
		<-done
		_ = db.Close()
	})

	return &testEnv{
		t: t, dir: dir, db: db, kr: kr, stage: stage, drvSrv: drvSrv, eng: eng,
		s3Srv: s3Srv, cancel: cancel, done: done, ak: key.AccessKeyID, sk: sk, bucket: bkt,
	}
}

func (e *testEnv) s3Client() *s3.Client {
	return s3.New(s3.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(e.s3Srv.URL),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider(e.ak, e.sk, ""),
	})
}

func (e *testEnv) driveClient() drive.Adapter {
	return google.NewClient(google.Options{
		BaseURL:       e.drvSrv.URL(),
		TokenProvider: func(context.Context) (string, error) { return "tok", nil },
	})
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestRemoteAndLocalAckVerticalSlice(t *testing.T) {
	ctx := context.Background()

	// Remote mode: succeeds only after Drive verifies.
	rem := newTestEnv(t, types.AckModeRemote, nil)
	cli := rem.s3Client()
	data := bytes.Repeat([]byte("remote-verified-backup-"), 15000) // ~345 KiB

	if _, err := cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("amp"), Key: aws.String("Minecraft/world.zip"),
		Body: bytes.NewReader(data), ContentType: aws.String("application/zip"),
	}); err != nil {
		t.Fatalf("remote PutObject: %v", err)
	}
	gen, _, err := rem.db.GetCurrentGeneration(ctx, rem.bucket.ID, "Minecraft/world.zip")
	if err != nil || gen.State != types.GenVerified || gen.DriveFileID == "" {
		t.Fatalf("expected verified Drive generation, got gen=%+v err=%v", gen, err)
	}
	getOut, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("amp"), Key: aws.String("Minecraft/world.zip")})
	if err != nil {
		t.Fatalf("remote GetObject: %v", err)
	}
	got, _ := io.ReadAll(getOut.Body)
	_ = getOut.Body.Close()
	if !bytes.Equal(got, data) {
		t.Fatal("remote GET byte mismatch")
	}

	// Remote mode MUST fail (never return early 200) when Drive auth fails.
	rem.drvSrv.Faults.AuthRevoked = true
	if _, err := cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("amp"), Key: aws.String("should-wait.zip"), Body: bytes.NewReader([]byte("pending")),
	}); err == nil {
		t.Fatal("expected remote mode PUT to fail on Drive outage, not return early 200")
	}

	// Local ack mode: returns 200 immediately even while Drive auth is revoked, serves local_only, then verifies once restored.
	loc := newTestEnv(t, types.AckModeLocal, nil)
	loc.drvSrv.Faults.AuthRevoked = true
	locCli := loc.s3Client()
	localPayload := []byte("durable-local-ack-payload")
	if _, err := locCli.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("amp"), Key: aws.String("fast.zip"), Body: bytes.NewReader(localPayload),
	}); err != nil {
		t.Fatalf("local-ack PutObject failed during Drive outage: %v", err)
	}
	lgen, _, err := loc.db.GetCurrentGeneration(ctx, loc.bucket.ID, "fast.zip")
	if err != nil || lgen.State != types.GenLocalOnly {
		t.Fatalf("expected local_only state, got %+v err=%v", lgen, err)
	}
	// Readable immediately from local cache.
	lo, err := locCli.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("amp"), Key: aws.String("fast.zip")})
	if err != nil {
		t.Fatalf("local-ack immediate GET failed: %v", err)
	}
	lb, _ := io.ReadAll(lo.Body)
	_ = lo.Body.Close()
	if !bytes.Equal(lb, localPayload) {
		t.Fatal("local-ack GET mismatch")
	}

	// Restore Drive auth and reconnect as the OAuth callback does. The first attempt may still be failing.
	loc.drvSrv.Faults.AuthRevoked = false
	loc.eng.SetDriveAdapter(ctx, loc.driveClient())
	waitVerified(t, loc, "fast.zip")
}

// revokedAdapter holds its first folder call until released, then reports lost authorization.
type revokedAdapter struct {
	drive.Adapter
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (a *revokedAdapter) EnsureFolder(context.Context, string, string, map[string]string) (*drive.File, error) {
	a.once.Do(func() { close(a.entered) })
	<-a.release
	return nil, types.ErrDriveAuth
}

// A job that fails with the old authorization after Drive was reconnected must not stay paused:
// the reconnect has already resumed paused jobs and nothing would wake this one again.
func TestReconnectDuringFailingUploadResumesJob(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, types.AckModeLocal, nil)
	revoked := &revokedAdapter{entered: make(chan struct{}), release: make(chan struct{})}
	env.eng.SetDriveAdapter(ctx, revoked)

	if _, err := env.s3Client().PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("amp"), Key: aws.String("reconnect.zip"), Body: bytes.NewReader([]byte("payload")),
	}); err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	select {
	case <-revoked.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("upload did not start")
	}
	env.eng.SetDriveAdapter(ctx, env.driveClient())
	close(revoked.release)

	waitVerified(t, env, "reconnect.zip")
}

// slowChunkAdapter counts uploads of the 7-byte test object, not the recovery manifest, and holds the first chunk longer than the job lease.
type slowChunkAdapter struct {
	drive.Adapter
	hold   time.Duration
	chunks atomic.Int32
}

func (a *slowChunkAdapter) UploadChunk(ctx context.Context, uri string, off int64, body io.Reader, n, total int64) (drive.ChunkResult, error) {
	if total == 7 && a.chunks.Add(1) == 1 {
		time.Sleep(a.hold)
	}
	return a.Adapter.UploadChunk(ctx, uri, off, body, n, total)
}

// One slow chunk must not let a second worker take over a job that is still running.
func TestSlowChunkKeepsJobLease(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, types.AckModeLocal, nil)
	slow := &slowChunkAdapter{Adapter: env.driveClient(), hold: 4 * time.Second}
	env.eng.SetDriveAdapter(ctx, slow)
	if _, err := env.s3Client().PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("amp"), Key: aws.String("slow.zip"), Body: bytes.NewReader([]byte("payload")),
	}); err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	time.Sleep(slow.hold)
	waitVerified(t, env, "slow.zip")
	if n := slow.chunks.Load(); n != 1 {
		t.Fatalf("job was taken over while running: %d chunk uploads", n)
	}
}

func TestResumableDropDigestFaultAndReadBackFallback(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, types.AckModeLocal, nil)
	cli := env.s3Client()
	payload := bytes.Repeat([]byte("chunk-resume-verify-"), 30000) // ~600 KiB (> 2 chunks)

	// Case 1: omit sha256Checksum -> client must read back and still verify cleanly!
	env.drvSrv.Faults.OmitNextDigest = true
	if _, err := cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("amp"), Key: aws.String("readback.zip"), Body: bytes.NewReader(payload),
	}); err != nil {
		t.Fatalf("PutObject readback: %v", err)
	}
	waitVerified(t, env, "readback.zip")

	// Case 2: ambiguous final response (file created on Drive, 503 returned) -> offset probe must NOT duplicate!
	beforeCount := env.drvSrv.FileCount(false)
	env.drvSrv.Faults.DropFinalResponseOnce = true
	if _, err := cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("amp"), Key: aws.String("ambig.zip"), Body: bytes.NewReader(payload),
	}); err != nil {
		t.Fatalf("PutObject ambig: %v", err)
	}
	waitVerified(t, env, "ambig.zip")
	// Wait until ambig.zip's background job finishes SyncRecoveryManifest before injecting next fault.
	jobDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(jobDeadline) {
		active, _ := env.db.ListJobs(ctx, true, 10)
		allDone := true
		for _, j := range active {
			if j.ObjectKey == "ambig.zip" && j.State != types.JobCompleted {
				allDone = false
				break
			}
		}
		if allDone {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	// +2 accounts for object + manifest (not duplicate object).
	if env.drvSrv.FileCount(false)-beforeCount > 2 {
		t.Fatalf("ambiguous final response created duplicate Drive files: before=%d after=%d", beforeCount, env.drvSrv.FileCount(false))
	}

	// Case 3: corrupted remote digest -> blocks verification, preserves local source, opens critical incident.
	env.drvSrv.Faults.CorruptNextDigest = true
	if _, err := cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("amp"), Key: aws.String("corrupt.zip"), Body: bytes.NewReader([]byte("must-keep-safe")),
	}); err != nil {
		t.Fatalf("PutObject corrupt: %v", err)
	}
	foundChecksumInc := false
	incDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(incDeadline) {
		incs, _ := env.db.ListIncidents(ctx, true, 10)
		for _, inc := range incs {
			if inc.Category == "integrity" {
				foundChecksumInc = true
				break
			}
		}
		if foundChecksumInc {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !foundChecksumInc {
		incs, _ := env.db.ListIncidents(ctx, true, 10)
		t.Fatalf("expected integrity incident on corrupt remote digest, got %+v", incs)
	}
}

func TestMultipartReplacementTrashAndEviction(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, types.AckModeRemote, nil)
	cli := env.s3Client()

	// Multipart upload (2 parts streamed sequentially without concatenation).
	cm, err := cli.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String("amp"), Key: aws.String("Minecraft/large.zip"),
	})
	if err != nil {
		t.Fatalf("CreateMultipartUpload: %v", err)
	}
	p1 := bytes.Repeat([]byte("1"), 200*1024)
	p2 := bytes.Repeat([]byte("2"), 150*1024)
	up1, err := cli.UploadPart(ctx, &s3.UploadPartInput{
		Bucket: aws.String("amp"), Key: aws.String("Minecraft/large.zip"),
		UploadId: cm.UploadId, PartNumber: aws.Int32(1), Body: bytes.NewReader(p1),
	})
	if err != nil {
		t.Fatalf("UploadPart 1: %v", err)
	}
	up2, err := cli.UploadPart(ctx, &s3.UploadPartInput{
		Bucket: aws.String("amp"), Key: aws.String("Minecraft/large.zip"),
		UploadId: cm.UploadId, PartNumber: aws.Int32(2), Body: bytes.NewReader(p2),
	})
	if err != nil {
		t.Fatalf("UploadPart 2: %v", err)
	}
	if _, err := cli.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: aws.String("amp"), Key: aws.String("Minecraft/large.zip"), UploadId: cm.UploadId,
		MultipartUpload: &s3types.CompletedMultipartUpload{
			Parts: []s3types.CompletedPart{
				{PartNumber: aws.Int32(1), ETag: up1.ETag},
				{PartNumber: aws.Int32(2), ETag: up2.ETag},
			},
		},
	}); err != nil {
		t.Fatalf("CompleteMultipartUpload: %v", err)
	}
	full := append(append([]byte(nil), p1...), p2...)
	go1, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("amp"), Key: aws.String("Minecraft/large.zip")})
	if err != nil {
		t.Fatalf("GetObject multipart: %v", err)
	}
	got, _ := io.ReadAll(go1.Body)
	_ = go1.Body.Close()
	if sha256Hex(got) != sha256Hex(full) {
		t.Fatal("multipart SHA-256 mismatch")
	}

	// Replacement creates new Drive file and trashes superseded one!
	v1Gen, _, _ := env.db.GetCurrentGeneration(ctx, env.bucket.ID, "Minecraft/large.zip")
	v2Data := []byte("brand-new-verified-version-2")
	if _, err := cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("amp"), Key: aws.String("Minecraft/large.zip"), Body: bytes.NewReader(v2Data),
	}); err != nil {
		t.Fatalf("replace PutObject: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	v2Gen, _, _ := env.db.GetCurrentGeneration(ctx, env.bucket.ID, "Minecraft/large.zip")
	if v2Gen.DriveFileID == v1Gen.DriveFileID {
		t.Fatal("expected replacement to upload a NEW Drive file ID")
	}
	// Cache eviction frees verified v2 file so GET falls back to Drive seamlessly!
	freed, err := env.eng.EvictVerifiedCache(ctx, time.Now().Unix()+10, 0)
	if err != nil || freed < int64(len(v2Data)) {
		t.Fatalf("EvictVerifiedCache: freed=%d err=%v", freed, err)
	}
	go2, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("amp"), Key: aws.String("Minecraft/large.zip")})
	if err != nil {
		t.Fatalf("GetObject after cache eviction (Drive fallback): %v", err)
	}
	got2, _ := io.ReadAll(go2.Body)
	_ = go2.Body.Close()
	if !bytes.Equal(got2, v2Data) {
		t.Fatal("Drive fallback byte mismatch after eviction")
	}

	// Delete moves to trash (no permanent purge).
	if _, err := cli.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String("amp"), Key: aws.String("Minecraft/large.zip"),
	}); err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, ok := env.drvSrv.GetRawBytes(v2Gen.DriveFileID); !ok {
		t.Fatal("expected deleted file to remain in Drive trash, not permanently purged")
	}
}

func TestFreshInstallDiscoveryAndMissingReconciliation(t *testing.T) {
	ctx := context.Background()
	sharedDrive := fakedrive.NewServer()
	defer sharedDrive.Close()

	// Original install writes backups + a foreign manual file exists in Drive.
	orig := newTestEnv(t, types.AckModeRemote, sharedDrive)
	origCli := orig.s3Client()
	payload := []byte("recoverable-across-total-lxc-loss-æøå")
	keyName := "Minecraft/Survîval World/backup 01.zip"
	if _, err := origCli.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("amp"), Key: aws.String(keyName), Body: bytes.NewReader(payload),
	}); err != nil {
		t.Fatalf("orig PutObject: %v", err)
	}
	origGen, _, _ := orig.db.GetCurrentGeneration(ctx, orig.bucket.ID, keyName)
	var rootFolderID string
	_ = orig.db.SQL().QueryRowContext(ctx, "SELECT root_folder_id FROM drive_sync_state WHERE id = 1;").Scan(&rootFolderID)
	sharedDrive.AddForeignFile(rootFolderID, "manual-note.txt", []byte("ignore-inside-root"))
	sharedDrive.AddForeignFile("", "unrelated-photo.jpg", []byte("ignore-outside-root"))

	// Simulate fresh LXC with empty SQLite database & same Drive account!
	freshDir := t.TempDir()
	freshKR, _ := crypto.LoadOrCreateKeyFile(filepath.Join(freshDir, "master.key"))
	freshDB, _ := catalog.Open(filepath.Join(freshDir, "havnbyte.db"))
	defer func() { _ = freshDB.Close() }()
	freshStage, _ := staging.New(staging.Options{Root: filepath.Join(freshDir, "cache")})
	freshEng := transfer.NewEngine(transfer.Options{
		DB: freshDB, Keyring: freshKR, Staging: freshStage,
		Drive: google.NewClient(google.Options{
			BaseURL:       sharedDrive.URL(),
			TokenProvider: func(context.Context) (string, error) { return "tok", nil },
		}),
	})

	// Dry run first.
	dry, err := freshEng.DiscoverFromDrive(ctx, true)
	if err != nil || !dry.ManifestUsed || dry.ObjectsFound != 1 {
		t.Fatalf("dry discovery unexpected: %+v err=%v", dry, err)
	}
	// Only the manual note is foreign; the folders Havnbyte made for the nested key are not.
	if dry.ForeignIgnored != 1 {
		t.Fatalf("ForeignIgnored = %d, want 1", dry.ForeignIgnored)
	}
	// Apply rebuild.
	applied, err := freshEng.DiscoverFromDrive(ctx, false)
	if err != nil || applied.ObjectsImported != 1 {
		t.Fatalf("apply discovery unexpected: %+v err=%v", applied, err)
	}
	rc, _, _, _, err := freshEng.GetObject(ctx, "amp", keyName, -1, -1)
	if err != nil {
		t.Fatalf("fresh GetObject: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, payload) {
		t.Fatalf("recovered bytes mismatch: got %q want %q", got, payload)
	}

	// Auth failure during reconciliation MUST NOT mark file missing!
	sharedDrive.Faults.AuthRevoked = true
	if _, err := freshEng.ReconcileMissingFiles(ctx); err == nil {
		t.Fatal("expected auth error from ReconcileMissingFiles")
	}
	objs, _ := freshDB.ListObjects(ctx, "", "", true)
	if objs[0].MissingState != "ok" {
		t.Fatalf("auth error falsely flagged file as %q", objs[0].MissingState)
	}
	sharedDrive.Faults.AuthRevoked = false

	// Direct trash in Drive IS flagged as trashed and can be restored.
	sharedDrive.TrashFileDirect(origGen.DriveFileID)
	n, err := freshEng.ReconcileMissingFiles(ctx)
	if err != nil || n != 1 {
		t.Fatalf("ReconcileMissingFiles trashed: n=%d err=%v", n, err)
	}
	objs, _ = freshDB.ListObjects(ctx, "", "", true)
	if objs[0].MissingState != "trashed" {
		t.Fatalf("expected missing_state=trashed, got %q", objs[0].MissingState)
	}
	if err := freshEng.RestoreMissingFromTrash(ctx, objs[0].ObjectID); err != nil {
		t.Fatalf("RestoreMissingFromTrash: %v", err)
	}
	objs, _ = freshDB.ListObjects(ctx, "", "", true)
	if objs[0].MissingState != "ok" {
		t.Fatalf("expected missing_state=ok after restore, got %q", objs[0].MissingState)
	}
}

func TestCrashRestartResumeQuotaLeasesAndRetention(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	kr, err := crypto.LoadOrCreateKeyFile(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("LoadOrCreateKeyFile: %v", err)
	}
	dbPath := filepath.Join(dir, "havnbyte.db")
	cacheDir := filepath.Join(dir, "cache")
	db, err := catalog.Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	stage, err := staging.New(staging.Options{
		Root:         cacheDir,
		ReserveBytes: 512 * 1024,
		SpaceFn: func(string) (int64, int64, error) {
			return 50 * 1024 * 1024, 25 * 1024 * 1024, nil
		},
	})
	if err != nil {
		t.Fatalf("staging.New: %v", err)
	}
	drvSrv := fakedrive.NewServer()
	defer drvSrv.Close()
	drvCli := google.NewClient(google.Options{
		BaseURL:       drvSrv.URL(),
		TokenProvider: func(context.Context) (string, error) { return "tok", nil },
	})

	// Bucket with 400 KiB quota + local ack mode.
	bkt, err := db.CreateBucket(ctx, types.Bucket{
		Name: "quota-bkt", AckMode: types.AckModeLocal, QuotaBytes: 400 * 1024,
		RetentionEnabled: true, RetentionMaxVersions: 1,
	})
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	eng := transfer.NewEngine(transfer.Options{
		DB: db, Keyring: kr, Staging: stage, Drive: drvCli,
		ChunkSize: 256 * 1024, PollInterval: 40 * time.Millisecond, MaxConcurrency: 1,
		GlobalQuotaBytes: 600 * 1024,
	})

	// Exceeding bucket quota must reject cleanly.
	if _, err := eng.PutObject(ctx, s3gw.PutInput{
		Bucket: "quota-bkt", Key: "too-big.bin", ContentLen: 500 * 1024,
		Body: bytes.NewReader(bytes.Repeat([]byte("x"), 500*1024)),
	}); err == nil {
		t.Fatal("expected quota rejection for oversized object")
	}

	// Simulate mid-chunk drop with partial accept (64 KiB) then stop engine completely ("crash").
	drvSrv.Faults.FailNextChunkCount = 1
	drvSrv.Faults.PartialAcceptOnDrop = 64 * 1024
	payload := bytes.Repeat([]byte("crash-resume-data-0123456789abcd"), 10000) // ~320 KiB
	if _, err := eng.PutObject(ctx, s3gw.PutInput{
		Bucket: "quota-bkt", Key: "resume.bin", ContentLen: int64(len(payload)),
		Body: bytes.NewReader(payload), ContentType: "application/octet-stream",
	}); err != nil {
		t.Fatalf("PutObject local: %v", err)
	}
	c1, cancel1 := context.WithCancel(ctx)
	d1 := make(chan struct{})
	go func() { eng.Run(c1); close(d1) }()
	time.Sleep(180 * time.Millisecond)
	cancel1()
	<-d1
	_ = db.Close()

	// Cache eviction while unverified MUST NOT discard the only copy of accepted pending bytes.
	db2, err := catalog.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer func() { _ = db2.Close() }()
	stage2, err := staging.New(staging.Options{
		Root:         cacheDir,
		ReserveBytes: 512 * 1024,
		SpaceFn:      func(string) (int64, int64, error) { return 50 * 1024 * 1024, 25 * 1024 * 1024, nil },
	})
	if err != nil {
		t.Fatalf("reopen staging: %v", err)
	}
	eng2 := transfer.NewEngine(transfer.Options{
		DB: db2, Keyring: kr, Staging: stage2, Drive: drvCli,
		ChunkSize: 256 * 1024, PollInterval: 30 * time.Millisecond, MaxConcurrency: 1,
	})
	freedPending, _ := eng2.EvictVerifiedCache(ctx, time.Now().Unix()+3600, 1024*1024)
	if freedPending != 0 {
		t.Fatalf("eviction discarded unverified pending bytes: %d", freedPending)
	}

	// Resume on fresh engine and force immediate retry of scheduled job.
	jobs, _ := db2.ListJobs(ctx, true, 10)
	for _, j := range jobs {
		_ = db2.RetryJobNow(ctx, j.ID)
	}
	c2, cancel2 := context.WithCancel(ctx)
	d2 := make(chan struct{})
	go func() { eng2.Run(c2); close(d2) }()
	defer func() { cancel2(); <-d2 }()

	deadline := time.Now().Add(5 * time.Second)
	var gen *catalog.GenerationRecord
	for time.Now().Before(deadline) {
		gen, _, _ = db2.GetCurrentGeneration(ctx, bkt.ID, "resume.bin")
		if gen != nil && gen.State == types.GenVerified {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if gen == nil || gen.State != types.GenVerified {
		t.Fatalf("resumed job did not verify after restart: %+v", gen)
	}

	// Verify eviction skips actively leased file.
	rc, _, _, _, err := eng2.GetObject(ctx, "quota-bkt", "resume.bin", -1, -1)
	if err != nil {
		t.Fatalf("GetObject while testing lease: %v", err)
	}
	freedLeased, _ := eng2.EvictVerifiedCache(ctx, time.Now().Unix()+3600, 1024*1024)
	if freedLeased != 0 {
		_ = rc.Close()
		t.Fatalf("eviction removed actively leased file: %d", freedLeased)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, payload) {
		t.Fatal("resumed object bytes mismatch")
	}

	// Add a second object (after lifting quota) to verify retention preview & apply (trash-only).
	bkt.QuotaBytes = 0
	_ = db2.UpdateBucket(ctx, *bkt)
	v2 := []byte("newer-backup-object")
	if _, err := eng2.PutObject(ctx, s3gw.PutInput{
		Bucket: "quota-bkt", Key: "new.bin", ContentLen: int64(len(v2)), Body: bytes.NewReader(v2),
	}); err != nil {
		t.Fatalf("PutObject new.bin: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	preview, err := eng2.PreviewRetention(ctx, bkt.ID)
	if err != nil || preview.AffectedCount != 1 {
		t.Fatalf("PreviewRetention: %+v err=%v", preview, err)
	}
	if _, err := eng2.ApplyRetention(ctx, bkt.ID); err != nil {
		t.Fatalf("ApplyRetention: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, ok := drvSrv.GetRawBytes(gen.DriveFileID); !ok {
		t.Fatal("retention permanently deleted Drive file instead of trashing")
	}
	// Verify local-ack multipart immediate read before Drive completes.
	drvSrv.Faults.AuthRevoked = true
	uid, err := eng2.CreateMultipartUpload(ctx, "quota-bkt", "mp-local.bin", "application/octet-stream", nil)
	if err != nil {
		t.Fatalf("CreateMultipartUpload: %v", err)
	}
	p1, err := eng2.UploadPart(ctx, "quota-bkt", "mp-local.bin", uid, 1, 5, bytes.NewReader([]byte("hello")))
	if err != nil {
		t.Fatalf("UploadPart 1: %v", err)
	}
	p2, err := eng2.UploadPart(ctx, "quota-bkt", "mp-local.bin", uid, 2, 6, bytes.NewReader([]byte(" world")))
	if err != nil {
		t.Fatalf("UploadPart 2: %v", err)
	}
	if _, err := eng2.CompleteMultipartUpload(ctx, "quota-bkt", "mp-local.bin", uid, []s3gw.CompletePart{
		{PartNumber: 1, ETag: p1.ETag}, {PartNumber: 2, ETag: p2.ETag},
	}); err != nil {
		t.Fatalf("CompleteMultipartUpload local: %v", err)
	}
	mrc, _, _, _, err := eng2.GetObject(ctx, "quota-bkt", "mp-local.bin", -1, -1)
	if err != nil {
		t.Fatalf("immediate GET on local_only multipart failed: %v", err)
	}
	mpGot, _ := io.ReadAll(mrc)
	_ = mrc.Close()
	if string(mpGot) != "hello world" {
		t.Fatalf("local_only multipart GET got %q want %q", mpGot, "hello world")
	}
}

func waitVerified(t *testing.T, env *testEnv, key string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		g, _, err := env.db.GetCurrentGeneration(context.Background(), env.bucket.ID, key)
		if err == nil && g.State == types.GenVerified {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s to reach verified state", key)
}

// A client whose completion call timed out, or whose gateway restarted, retries it. The retry must
// follow the queued job instead of failing, and must not succeed before Drive has verified the bytes.
func TestCompleteMultipartRetryReattachesToQueuedJob(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, types.AckModeRemote, nil)
	key := "Minecraft/retry.zip"
	uid, err := env.eng.CreateMultipartUpload(ctx, "amp", key, "application/zip", nil)
	if err != nil {
		t.Fatalf("CreateMultipartUpload: %v", err)
	}
	payload := bytes.Repeat([]byte("r"), 700*1024)
	p, err := env.eng.UploadPart(ctx, "amp", key, uid, 1, int64(len(payload)), bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("UploadPart: %v", err)
	}
	parts := []s3gw.CompletePart{{PartNumber: 1, ETag: p.ETag}}

	env.drvSrv.Faults.AuthRevoked = true
	if _, err := env.eng.CompleteMultipartUpload(ctx, "amp", key, uid, parts); !errors.Is(err, types.ErrDriveAuth) {
		t.Fatalf("first completion: want ErrDriveAuth, got %v", err)
	}
	if _, err := env.eng.CompleteMultipartUpload(ctx, "amp", key, uid, parts); !errors.Is(err, types.ErrDriveAuth) {
		t.Fatalf("retry while paused must report the job's state, got %v", err)
	}

	env.drvSrv.Faults.AuthRevoked = false
	if err := env.db.ResumePausedAuthJobs(ctx); err != nil {
		t.Fatalf("ResumePausedAuthJobs: %v", err)
	}
	meta, err := env.eng.CompleteMultipartUpload(ctx, "amp", key, uid, parts)
	if err != nil {
		t.Fatalf("retry after recovery: %v", err)
	}
	if meta.State != types.GenVerified || meta.SHA256Hex != sha256Hex(payload) || meta.Size != int64(len(payload)) {
		t.Fatalf("retry succeeded without a verified object: %+v", meta)
	}
	var jobs int
	if err := env.db.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM transfer_jobs WHERE upload_id = ?;", uid).Scan(&jobs); err != nil || jobs != 1 {
		t.Fatalf("retries must reuse one upload job, got %d (err %v)", jobs, err)
	}
}
