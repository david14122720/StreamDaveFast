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

type transcodeFunc func(ctx context.Context, inputPath, outputDir string, onProgress func(int)) (*TranscodeResult, error)

// Queue gestiona los trabajos de transcodificación en segundo plano
type Queue struct {
	jobs    map[string]*Job
	pending chan *Job
	mu      sync.RWMutex
	wg      sync.WaitGroup

	// subscribers reciben snapshots inmutables en cada cambio de estado o
	// progreso; el envío es no bloqueante y colapsa al último snapshot.
	subscribers map[chan []*Job]struct{}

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
		jobs:        make(map[string]*Job),
		pending:     make(chan *Job, 100), // Buffer de 100 trabajos
		subscribers: make(map[chan []*Job]struct{}),
		ctx:         ctx,
		cancel:      cancel,
		transcode:   transcode,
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
	q.publishLocked()
	enqueued := cloneJob(job)
	q.mu.Unlock()

	q.pending <- job
	fmt.Printf("📋 Trabajo encolado: %s (%s)\n", videoName, id)
	return enqueued, nil
}

// GetJob obtiene una copia segura del estado de un trabajo.
func (q *Queue) GetJob(id string) (*Job, bool) {
	q.mu.RLock()
	defer q.mu.RUnlock()
	job, ok := q.jobs[id]
	if !ok {
		return nil, false
	}
	return cloneJob(job), true
}

// GetAllJobs devuelve copias de todos los trabajos.
func (q *Queue) GetAllJobs() []*Job {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.snapshotLocked()
}

func cloneJob(job *Job) *Job {
	if job == nil {
		return nil
	}
	cloned := *job
	if job.StartedAt != nil {
		t := *job.StartedAt
		cloned.StartedAt = &t
	}
	if job.FinishedAt != nil {
		t := *job.FinishedAt
		cloned.FinishedAt = &t
	}
	if job.Result != nil {
		result := *job.Result
		if job.Result.Qualities != nil {
			result.Qualities = make([]string, len(job.Result.Qualities))
			copy(result.Qualities, job.Result.Qualities)
		}
		cloned.Result = &result
	}
	return &cloned
}

func cloneJobs(jobs []*Job) []*Job {
	cloned := make([]*Job, len(jobs))
	for i, job := range jobs {
		cloned[i] = cloneJob(job)
	}
	return cloned
}

func (q *Queue) snapshotLocked() []*Job {
	jobs := make([]*Job, 0, len(q.jobs))
	for _, job := range q.jobs {
		jobs = append(jobs, cloneJob(job))
	}
	return jobs
}

// publishLocked emite un snapshot a cada suscriptor sin bloquear la cola.
// Si un suscriptor está lento se descarta su snapshot pendiente y se entrega
// el más reciente (coalescencia). Debe llamarse con q.mu tomado.
func (q *Queue) publishLocked() {
	if q.closed || len(q.subscribers) == 0 {
		return
	}
	base := q.snapshotLocked()
	for ch := range q.subscribers {
		select {
		case <-ch:
		default:
		}
		snapshot := cloneJobs(base)
		select {
		case ch <- snapshot:
		default:
		}
	}
}

// Subscribe registra un suscriptor que recibe un snapshot de todos los
// trabajos ante cada cambio de estado o progreso. El canal no bloquea a la
// cola: si el consumidor se atrasa, los snapshots pendientes se colapsan al
// último. El canal se cierra al llamar la función cancel o al cerrar la cola.
func (q *Queue) Subscribe() (<-chan []*Job, func()) {
	q.mu.Lock()
	defer q.mu.Unlock()

	ch := make(chan []*Job, 1)
	if q.closed {
		close(ch)
		return ch, func() {}
	}
	q.subscribers[ch] = struct{}{}

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			q.mu.Lock()
			defer q.mu.Unlock()
			if _, ok := q.subscribers[ch]; ok {
				delete(q.subscribers, ch)
				close(ch)
			}
		})
	}
	return ch, cancel
}

func (q *Queue) updateProgress(id string, progress int) {
	if progress < 0 {
		progress = 0
	}
	if progress > 100 {
		progress = 100
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	job, ok := q.jobs[id]
	if !ok || job.Status != StatusProcessing {
		return
	}
	if progress <= job.Progress {
		return
	}
	job.Progress = progress
	q.publishLocked()
}

// worker procesa trabajos de la cola
func (q *Queue) worker(id int) {
	defer q.wg.Done()
	for queued := range q.pending {
		jobID := queued.ID

		q.mu.Lock()
		job, ok := q.jobs[jobID]
		if !ok {
			q.mu.Unlock()
			continue
		}
		job.Status = StatusProcessing
		now := time.Now()
		job.StartedAt = &now
		inputPath := job.InputPath
		outputDir := job.OutputDir
		videoName := job.VideoName
		q.publishLocked()
		q.mu.Unlock()

		fmt.Printf("🔧 Worker %d procesando: %s\n", id, videoName)

		// Ejecutar transcodificación notificando progreso 0-100.
		result, err := q.transcode(q.ctx, inputPath, outputDir, func(progress int) {
			q.updateProgress(jobID, progress)
		})
		q.finishJob(id, jobID, videoName, result, err)
	}
}

func (q *Queue) finishJob(workerID int, jobID, videoName string, result *TranscodeResult, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	job, ok := q.jobs[jobID]
	if !ok {
		return
	}
	finishedAt := time.Now()
	job.FinishedAt = &finishedAt
	if err != nil {
		job.Status = StatusFailed
		job.Error = err.Error()
		fmt.Printf("❌ Worker %d falló en: %s - %v\n", workerID, videoName, err)
	} else {
		job.Status = StatusCompleted
		job.Progress = 100
		job.Result = result
		fmt.Printf("✅ Worker %d completó: %s\n", workerID, videoName)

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
	q.publishLocked()
}

// Close cierra la cola, cancela el trabajo en curso y espera a que los
// workers terminen. Es seguro llamarlo más de una vez.
func (q *Queue) Close() {
	q.closeOnce.Do(func() {
		q.mu.Lock()
		q.closed = true
		for ch := range q.subscribers {
			delete(q.subscribers, ch)
			close(ch)
		}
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
