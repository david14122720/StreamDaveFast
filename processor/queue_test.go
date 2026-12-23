package processor

import (
	"context"
	"errors"
	"fmt"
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
	if !ok || got != first {
		t.Errorf("GetJob(job-1) = (%v, %v), want original job %p", got, ok, first)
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

	got, ok := q.GetJob("job-a")
	if !ok || got != first {
		t.Errorf("GetJob(job-a) = (%v, %v), want (%p, true)", got, ok, first)
	}

	jobs := q.GetAllJobs()
	if len(jobs) != 2 {
		t.Fatalf("GetAllJobs() returned %d jobs, want 2", len(jobs))
	}
	byID := make(map[string]*Job, len(jobs))
	for _, job := range jobs {
		byID[job.ID] = job
	}
	if byID["job-a"] != first || byID["job-b"] != second {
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

	q := newQueue(1, func(ctx context.Context, inputPath, outputDir string) (*TranscodeResult, error) {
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
	if got.Result != stubResult {
		t.Errorf("completed job result = %p, want %p", got.Result, stubResult)
	}
	if got.FinishedAt == nil {
		t.Error("completed job FinishedAt is nil")
	}
}

func TestQueueWorkerMarksFailedJob(t *testing.T) {
	done := make(chan struct{})
	stubErr := errors.New("transcode boom")

	q := newQueue(1, func(ctx context.Context, inputPath, outputDir string) (*TranscodeResult, error) {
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
	q := newQueue(1, func(ctx context.Context, inputPath, outputDir string) (*TranscodeResult, error) {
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
	q := newQueue(1, func(ctx context.Context, inputPath, outputDir string) (*TranscodeResult, error) {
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
