package processor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestQueueRejectsDuplicateJobID(t *testing.T) {
	q := NewQueue(0)
	defer q.Close()

	first, err := q.Enqueue("job-1", "in.mp4", "out", "demo.mp4")
	if err != nil {
		t.Fatalf("first Enqueue: %v", err)
	}
	if first == nil {
		t.Fatal("first Enqueue returned nil job")
	}

	duplicate, err := q.Enqueue("job-1", "in-2.mp4", "out-2", "duplicate.mp4")
	if !errors.Is(err, ErrDuplicateJobID) {
		t.Fatalf("duplicate Enqueue error = %v, want ErrDuplicateJobID", err)
	}
	if duplicate != nil {
		t.Errorf("duplicate Enqueue returned non-nil job: %+v", duplicate)
	}

	jobs := q.GetAllJobs()
	if len(jobs) != 1 {
		t.Fatalf("GetAllJobs() returned %d jobs, want 1 (no orphan on duplicate)", len(jobs))
	}
	got, ok := q.GetJob("job-1")
	if !ok || got.ID != first.ID || got.Status != StatusQueued || got.InputPath != "in.mp4" {
		t.Errorf("GetJob(job-1) = (%+v, %v), want queued original job", got, ok)
	}
}

func TestQueueEnqueueAfterCloseReturnsError(t *testing.T) {
	q := NewQueue(0)
	q.Close()

	job, err := q.Enqueue("job-1", "in.mp4", "out", "demo.mp4")
	if !errors.Is(err, ErrQueueClosed) {
		t.Fatalf("Enqueue after Close error = %v, want ErrQueueClosed", err)
	}
	if job != nil {
		t.Errorf("Enqueue after Close returned non-nil job: %+v", job)
	}
	if _, ok := q.GetJob("job-1"); ok {
		t.Error("Enqueue after Close must not store the job")
	}
}

func TestQueueCloseIsIdempotent(t *testing.T) {
	q := NewQueue(1)

	q.Close()
	q.Close()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q.Close()
		}()
	}
	wg.Wait()
}

func TestQueueGetJobAndGetAllJobs(t *testing.T) {
	q := NewQueue(0)
	defer q.Close()

	if got, ok := q.GetJob("missing"); ok || got != nil {
		t.Errorf("GetJob(missing) = (%v, %v), want (nil, false)", got, ok)
	}

	first, err := q.Enqueue("job-a", "a.mp4", "out-a", "A")
	if err != nil {
		t.Fatalf("Enqueue job-a: %v", err)
	}
	second, err := q.Enqueue("job-b", "b.mp4", "out-b", "B")
	if err != nil {
		t.Fatalf("Enqueue job-b: %v", err)
	}
	if second.ID != "job-b" || second.InputPath != "b.mp4" {
		t.Errorf("Enqueue job-b returned unexpected snapshot: %+v", second)
	}

	got, ok := q.GetJob("job-a")
	if !ok || got.ID != "job-a" || got.InputPath != "a.mp4" {
		t.Errorf("GetJob(job-a) = (%+v, %v), want original job-a", got, ok)
	}

	jobs := q.GetAllJobs()
	if len(jobs) != 2 {
		t.Fatalf("GetAllJobs() returned %d jobs, want 2", len(jobs))
	}
	byID := make(map[string]*Job, len(jobs))
	for _, job := range jobs {
		byID[job.ID] = job
	}
	if byID["job-a"] == nil || byID["job-a"].InputPath != "a.mp4" || byID["job-b"] == nil || byID["job-b"].InputPath != "b.mp4" {
		t.Errorf("GetAllJobs() did not return the enqueued jobs: %+v", byID)
	}
	if first.Status != StatusQueued || first.Progress != 0 || first.CreatedAt.IsZero() {
		t.Errorf("new job has unexpected initial state: %+v", first)
	}
}

func TestQueueWorkerProcessesJob(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	stubResult := &TranscodeResult{
		VideoName:    "demo.mp4",
		ManifestPath: "/tmp/out/manifest.mpd",
		Qualities:    []string{"144p"},
	}

	q := newQueue(1, func(ctx context.Context, inputPath, outputDir string, _ func(int)) (*TranscodeResult, error) {
		close(started)
		<-release
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return stubResult, nil
	})
	defer q.Close()

	job, err := q.Enqueue("job-1", "in.mp4", "out", "demo.mp4")
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start processing the job")
	}

	got, ok := q.GetJob("job-1")
	if !ok {
		t.Fatal("GetJob(job-1) missing while processing")
	}
	if got.Status != StatusProcessing || got.StartedAt == nil {
		t.Errorf("job while processing = status %q startedAt %v, want processing with startedAt", got.Status, got.StartedAt)
	}

	close(release)

	deadline := time.Now().Add(2 * time.Second)
	for {
		got, ok = q.GetJob(job.ID)
		if !ok {
			t.Fatal("GetJob(job-1) missing after processing")
		}
		if got.Status == StatusCompleted {
			break
		}
		if got.Status == StatusFailed {
			t.Fatalf("job failed unexpectedly: %s", got.Error)
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for job completion")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if got.Progress != 100 {
		t.Errorf("completed job progress = %d, want 100", got.Progress)
	}
	if !reflect.DeepEqual(got.Result, stubResult) {
		t.Errorf("completed job result = %+v, want %+v", got.Result, stubResult)
	}
	if got.FinishedAt == nil {
		t.Error("completed job FinishedAt is nil")
	}
}

func TestQueueWorkerMarksFailedJob(t *testing.T) {
	done := make(chan struct{})
	stubErr := errors.New("transcode boom")

	q := newQueue(1, func(ctx context.Context, inputPath, outputDir string, _ func(int)) (*TranscodeResult, error) {
		defer close(done)
		return nil, stubErr
	})
	defer q.Close()

	if _, err := q.Enqueue("job-1", "in.mp4", "out", "demo.mp4"); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not run the job")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		got, ok := q.GetJob("job-1")
		if !ok {
			t.Fatal("GetJob(job-1) missing")
		}
		if got.Status == StatusFailed {
			if got.Error != stubErr.Error() {
				t.Errorf("failed job error = %q, want %q", got.Error, stubErr.Error())
			}
			if got.Result != nil {
				t.Errorf("failed job result = %+v, want nil", got.Result)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for failure; status=%q", got.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestQueueCloseCancelsInFlightJob(t *testing.T) {
	started := make(chan struct{})
	q := newQueue(1, func(ctx context.Context, inputPath, outputDir string, _ func(int)) (*TranscodeResult, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})

	if _, err := q.Enqueue("job-1", "in.mp4", "out", "demo.mp4"); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start processing the job")
	}

	closed := make(chan struct{})
	go func() {
		q.Close()
		close(closed)
	}()

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not cancel in-flight work")
	}

	got, ok := q.GetJob("job-1")
	if !ok {
		t.Fatal("GetJob(job-1) missing after Close")
	}
	if got.Status != StatusFailed {
		t.Errorf("canceled job status = %q, want failed", got.Status)
	}
}

func TestQueueConcurrentEnqueueAndClose(t *testing.T) {
	q := newQueue(1, func(ctx context.Context, inputPath, outputDir string, _ func(int)) (*TranscodeResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_, err := q.Enqueue(fmt.Sprintf("job-%d-%d", worker, j), "in.mp4", "out", "demo.mp4")
				if err != nil && !errors.Is(err, ErrQueueClosed) {
					t.Errorf("unexpected Enqueue error: %v", err)
				}
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		q.Close()
	}()
	wg.Wait()

	q.Close()
}

func waitForJob(t *testing.T, q *Queue, id string, pred func(*Job) bool) *Job {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		job, ok := q.GetJob(id)
		if ok && pred(job) {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for job %q; last=%+v", id, job)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestQueueSnapshotsAreDeepCopies(t *testing.T) {
	stubResult := &TranscodeResult{
		VideoName:    "demo.mp4",
		ManifestPath: "out/manifest.mpd",
		Qualities:    []string{"144p"},
	}
	q := newQueue(1, func(ctx context.Context, inputPath, outputDir string, _ func(int)) (*TranscodeResult, error) {
		return stubResult, nil
	})
	defer q.Close()

	enqueued, err := q.Enqueue("job-1", "in.mp4", "out", "demo.mp4")
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	// Mutating the value returned by Enqueue must not touch queue state.
	enqueued.Status = StatusFailed
	enqueued.Progress = 99
	enqueued.Result = &TranscodeResult{VideoName: "mutated"}

	completed := waitForJob(t, q, "job-1", func(j *Job) bool {
		return j.Status == StatusCompleted
	})
	if completed.Progress != 100 {
		t.Fatalf("completed progress = %d, want 100", completed.Progress)
	}
	if completed.StartedAt == nil || completed.FinishedAt == nil {
		t.Fatalf("completed job timestamps missing: %+v", completed)
	}
	if completed.Result == nil {
		t.Fatal("completed job result is nil")
	}

	// Mutate every nested pointer/slice on the snapshot and confirm fresh reads stay intact.
	completed.InputPath = "changed"
	completed.Status = StatusFailed
	*completed.StartedAt = time.Time{}
	*completed.FinishedAt = time.Time{}
	completed.Result.VideoName = "changed"
	completed.Result.Qualities[0] = "changed"

	fresh, ok := q.GetJob("job-1")
	if !ok {
		t.Fatal("GetJob(job-1) missing")
	}
	if fresh.InputPath != "in.mp4" || fresh.Status != StatusCompleted || fresh.Progress != 100 {
		t.Errorf("fresh job was mutated through snapshot: %+v", fresh)
	}
	if fresh.StartedAt == nil || fresh.StartedAt.IsZero() || fresh.FinishedAt == nil || fresh.FinishedAt.IsZero() {
		t.Errorf("fresh timestamps were mutated through snapshot: %+v", fresh)
	}
	if fresh.Result == nil || fresh.Result.VideoName != "demo.mp4" || !reflect.DeepEqual(fresh.Result.Qualities, []string{"144p"}) {
		t.Errorf("fresh result was mutated through snapshot: %+v", fresh.Result)
	}
	if fresh.Result == completed.Result {
		t.Error("GetJob returned shared Result pointer")
	}

	all := q.GetAllJobs()
	if len(all) != 1 {
		t.Fatalf("GetAllJobs() returned %d jobs, want 1", len(all))
	}
	if all[0] == fresh {
		t.Error("GetAllJobs should return independent copies")
	}
	all[0].VideoName = "mutated-all"
	all[0].Result.Qualities[0] = "mutated-all"
	allAgain := q.GetAllJobs()
	if allAgain[0].VideoName != "demo.mp4" || allAgain[0].Result.Qualities[0] != "144p" {
		t.Errorf("GetAllJobs snapshot mutation leaked into queue: %+v", allAgain[0])
	}
}

func TestQueueSubscribeCoalescesAndCancels(t *testing.T) {
	q := NewQueue(0)
	defer q.Close()

	events, cancel := q.Subscribe()
	defer cancel()

	for i := 0; i < 5; i++ {
		if _, err := q.Enqueue(fmt.Sprintf("job-%d", i), "in.mp4", "out", "demo.mp4"); err != nil {
			t.Fatalf("Enqueue %d: %v", i, err)
		}
	}

	select {
	case snap := <-events:
		if len(snap) != 5 {
			t.Fatalf("coalesced snapshot has %d jobs, want 5", len(snap))
		}
	case <-time.After(time.Second):
		t.Fatal("no snapshot received")
	}

	// A slow subscriber must not accumulate duplicate snapshots behind the latest.
	select {
	case extra := <-events:
		t.Fatalf("unexpected extra event beyond coalesced latest: %d jobs", len(extra))
	default:
	}

	cancel()
	cancel() // idempotent
	select {
	case _, ok := <-events:
		if ok {
			t.Fatal("subscription channel should be closed after cancel")
		}
	case <-time.After(time.Second):
		t.Fatal("subscription channel was not closed by cancel")
	}
}

func TestQueueSubscribeClosesOnQueueClose(t *testing.T) {
	q := NewQueue(0)
	events, cancel := q.Subscribe()
	defer cancel()

	q.Close()
	select {
	case snap, ok := <-events:
		if ok {
			t.Fatalf("expected closed channel on Close, got snapshot %v", snap)
		}
	case <-time.After(time.Second):
		t.Fatal("subscription not closed by Queue.Close")
	}

	after, cancelAfter := q.Subscribe()
	defer cancelAfter()
	if snap, ok := <-after; ok {
		t.Fatalf("Subscribe after Close should return closed channel, got %v", snap)
	}
	cancelAfter()
}

func TestQueueSubscribeEmitsProgressAndStatusChanges(t *testing.T) {
	progressDone := make(chan struct{})
	release := make(chan struct{})
	q := newQueue(1, func(ctx context.Context, inputPath, outputDir string, onProgress func(int)) (*TranscodeResult, error) {
		onProgress(40)
		onProgress(10) // non-monotonic update must be ignored
		onProgress(60)
		close(progressDone)
		<-release
		return &TranscodeResult{VideoName: "demo.mp4"}, nil
	})
	defer q.Close()
	var releaseOnce sync.Once
	releaseWorker := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseWorker()

	events, cancel := q.Subscribe()
	defer cancel()
	if _, err := q.Enqueue("job-1", "in.mp4", "out", "demo.mp4"); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	select {
	case <-progressDone:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not report progress")
	}

	job, ok := q.GetJob("job-1")
	if !ok || job.Status != StatusProcessing || job.Progress != 60 {
		t.Fatalf("job while processing = %+v, want processing at progress 60", job)
	}

	deadline := time.After(2 * time.Second)
	sawProgress := false
	for !sawProgress {
		select {
		case snap := <-events:
			for _, j := range snap {
				if j.ID == "job-1" && j.Status == StatusProcessing && j.Progress == 60 {
					sawProgress = true
				}
			}
		case <-deadline:
			t.Fatal("did not receive progress snapshot event")
		}
	}

	releaseWorker()

	deadline = time.After(2 * time.Second)
	for {
		select {
		case snap := <-events:
			for _, j := range snap {
				if j.ID == "job-1" && j.Status == StatusCompleted && j.Progress == 100 {
					return
				}
			}
		case <-deadline:
			t.Fatal("did not receive completed snapshot event")
		}
	}
}

func TestQueueSnapshotsSafeUnderConcurrentJSONEncoding(t *testing.T) {
	q := newQueue(1, func(ctx context.Context, inputPath, outputDir string, onProgress func(int)) (*TranscodeResult, error) {
		for i := 1; i <= 50; i++ {
			onProgress(i * 2)
		}
		return &TranscodeResult{VideoName: "demo.mp4", Qualities: []string{"144p"}, Duration: 5}, nil
	})
	defer q.Close()

	events, cancel := q.Subscribe()
	defer cancel()
	if _, err := q.Enqueue("job-1", "in.mp4", "out", "demo.mp4"); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		jobs := q.GetAllJobs()
		if _, err := json.Marshal(jobs); err != nil {
			t.Fatalf("marshal GetAllJobs: %v", err)
		}
		select {
		case snap, ok := <-events:
			if ok {
				if _, err := json.Marshal(snap); err != nil {
					t.Fatalf("marshal event snapshot: %v", err)
				}
			}
		default:
		}
		job, ok := q.GetJob("job-1")
		if ok {
			if _, err := json.Marshal(job); err != nil {
				t.Fatalf("marshal GetJob snapshot: %v", err)
			}
			if job.Status == StatusCompleted {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for completed job snapshot")
		}
		time.Sleep(time.Millisecond)
	}
}
