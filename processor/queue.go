package processor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// JobStatus representa el estado de un trabajo de procesamiento
type JobStatus string

const (
	StatusQueued     JobStatus = "queued"
	StatusProcessing JobStatus = "processing"
	StatusCompleted  JobStatus = "completed"
	StatusFailed     JobStatus = "failed"
)

var (
	// ErrQueueClosed se devuelve cuando se intenta encolar después de Close.
	ErrQueueClosed = errors.New("queue is closed")
	// ErrDuplicateJobID se devuelve cuando ya existe un trabajo con el mismo ID.
	ErrDuplicateJobID = errors.New("duplicate job id")
)

// Job representa un trabajo de transcodificación en la cola
type Job struct {
	ID         string           `json:"id"`
	InputPath  string           `json:"input_path"`
	OutputDir  string           `json:"output_dir"`
	VideoName  string           `json:"video_name"`
	Status     JobStatus        `json:"status"`
	Progress   int              `json:"progress"` // 0-100
	Error      string           `json:"error,omitempty"`
	Result     *TranscodeResult `json:"result,omitempty"`
	CreatedAt  time.Time        `json:"created_at"`
	StartedAt  *time.Time       `json:"started_at,omitempty"`
	FinishedAt *time.Time       `json:"finished_at,omitempty"`
}

type transcodeFunc func(ctx context.Context, inputPath, outputDir string) (*TranscodeResult, error)

// Queue gestiona los trabajos de transcodificación en segundo plano
type Queue struct {
	jobs    map[string]*Job
	pending chan *Job
	mu      sync.RWMutex
	wg      sync.WaitGroup

	// sendMu serializa Enqueue y el cierre de pending para que nunca se
	// envíe a un canal ya cerrado.
	sendMu    sync.Mutex
	closeOnce sync.Once
	closed    bool
	ctx       context.Context
	cancel    context.CancelFunc
	transcode transcodeFunc
}

// NewQueue crea una nueva cola de procesamiento
func NewQueue(workers int) *Queue {
	return newQueue(workers, transcodeJob)
}

func newQueue(workers int, transcode transcodeFunc) *Queue {
	ctx, cancel := context.WithCancel(context.Background())
	if transcode == nil {
		transcode = transcodeJob
	}
	q := &Queue{
		jobs:      make(map[string]*Job),
		pending:   make(chan *Job, 100), // Buffer de 100 trabajos
		ctx:       ctx,
		cancel:    cancel,
		transcode: transcode,
	}

	// Iniciar workers
	for i := 0; i < workers; i++ {
		q.wg.Add(1)
		go q.worker(i + 1)
	}

	return q
}

// Enqueue añade un nuevo trabajo a la cola. Rechaza IDs duplicados y
// encolados posteriores a Close sin entrar en pánico.
func (q *Queue) Enqueue(id, inputPath, outputDir, videoName string) (*Job, error) {
	job := &Job{
		ID:        id,
		InputPath: inputPath,
		OutputDir: outputDir,
		VideoName: videoName,
		Status:    StatusQueued,
		Progress:  0,
		CreatedAt: time.Now(),
	}

	q.sendMu.Lock()
	defer q.sendMu.Unlock()

	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return nil, ErrQueueClosed
	}
	if _, exists := q.jobs[id]; exists {
		q.mu.Unlock()
		return nil, ErrDuplicateJobID
	}
	q.jobs[id] = job
	q.mu.Unlock()

	q.pending <- job
	fmt.Printf("📋 Trabajo encolado: %s (%s)\n", videoName, id)
	return job, nil
}

// GetJob obtiene el estado de un trabajo
func (q *Queue) GetJob(id string) (*Job, bool) {
	q.mu.RLock()
	defer q.mu.RUnlock()
	job, ok := q.jobs[id]
	return job, ok
}

// GetAllJobs devuelve todos los trabajos
func (q *Queue) GetAllJobs() []*Job {
	q.mu.RLock()
	defer q.mu.RUnlock()
	jobs := make([]*Job, 0, len(q.jobs))
	for _, job := range q.jobs {
		jobs = append(jobs, job)
	}
	return jobs
}

// worker procesa trabajos de la cola
func (q *Queue) worker(id int) {
	defer q.wg.Done()
	for job := range q.pending {
		fmt.Printf("🔧 Worker %d procesando: %s\n", id, job.VideoName)

		q.mu.Lock()
		job.Status = StatusProcessing
		now := time.Now()
		job.StartedAt = &now
		q.mu.Unlock()

		// Ejecutar transcodificación
		result, err := q.transcode(q.ctx, job.InputPath, job.OutputDir)

		q.mu.Lock()
		finishedAt := time.Now()
		job.FinishedAt = &finishedAt
		if err != nil {
			job.Status = StatusFailed
			job.Error = err.Error()
			fmt.Printf("❌ Worker %d falló en: %s - %v\n", id, job.VideoName, err)
		} else {
			job.Status = StatusCompleted
			job.Progress = 100
			job.Result = result
			fmt.Printf("✅ Worker %d completó: %s\n", id, job.VideoName)

			// Verificar que el manifest.mpd existe y tiene contenido válido antes de borrar el original
			manifestPath := filepath.Join(job.OutputDir, "manifest.mpd")
			if _, err := os.Stat(manifestPath); err == nil {
				info, err := os.Stat(manifestPath)
				if err == nil && info.Size() > 0 {
					fmt.Printf("♻️ Borrando archivo original para ahorrar espacio: %s\n", job.InputPath)
					if removeErr := os.Remove(job.InputPath); removeErr != nil {
						fmt.Printf("⚠️ No se pudo borrar el archivo original: %v\n", removeErr)
					}
				} else {
					fmt.Printf("⚠️ No se borra el original: manifest.mpd vacío o corrupto\n")
				}
			} else {
				fmt.Printf("⚠️ No se borra el original: manifest.mpd no existe\n")
			}
		}
		q.mu.Unlock()
	}
}

// Close cierra la cola, cancela el trabajo en curso y espera a que los
// workers terminen. Es seguro llamarlo más de una vez.
func (q *Queue) Close() {
	q.closeOnce.Do(func() {
		q.mu.Lock()
		q.closed = true
		q.mu.Unlock()

		// Cancelar primero para desbloquear cualquier FFmpeg en vuelo.
		q.cancel()

		// Serializar con Enqueue antes de cerrar pending: un Enqueue que ya
		// pasó el chequeo de closed termina su envío, y los siguientes
		// reciben ErrQueueClosed.
		q.sendMu.Lock()
		close(q.pending)
		q.sendMu.Unlock()

		q.wg.Wait()
	})
}
