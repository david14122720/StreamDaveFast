package processor

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// QualityProfile define una variante de calidad para la transcodificación
type QualityProfile struct {
	Name         string
	MaxWidth     int
	MaxHeight    int
	VideoBitrate string
	Label        string
}

// VideoCodec define el codec de salida usado para el DASH.
type VideoCodec string

const (
	CodecH264 VideoCodec = "h264"
	CodecH265 VideoCodec = "h265"
	CodecAV1  VideoCodec = "av1"
)

// EncoderConfig contiene la configuración concreta que se pasará a FFmpeg.
type EncoderConfig struct {
	Codec       VideoCodec
	Encoder     string
	DisplayName string
	BitrateRate float64
}

// CheckFFmpeg verifica que FFmpeg esté instalado y tenga los codecs necesarios
func CheckFFmpeg() error {
	cmd := exec.Command("ffmpeg", "-version")
	return cmd.Run()
}

// Perfiles de calidad estándar (escalera de bitrate optimizada para evitar VBV underflow)
var QualityProfiles = []QualityProfile{
	{Name: "144p", MaxWidth: 256, MaxHeight: 144, VideoBitrate: "200k", Label: "Ultra Económico (GPRS/Edge)"},
	{Name: "240p", MaxWidth: 426, MaxHeight: 240, VideoBitrate: "400k", Label: "Económico (3G)"},
	{Name: "480p", MaxWidth: 854, MaxHeight: 480, VideoBitrate: "1500k", Label: "Estándar (WiFi)"},
	{Name: "720p", MaxWidth: 1280, MaxHeight: 720, VideoBitrate: "3000k", Label: "HD (4G/Fibra)"},
	{Name: "1080p", MaxWidth: 1920, MaxHeight: 1080, VideoBitrate: "5000k", Label: "Full HD (Pro)"},
	{Name: "1440p", MaxWidth: 2560, MaxHeight: 1440, VideoBitrate: "8000k", Label: "2K (Ultra HD)"},
	{Name: "2160p", MaxWidth: 3840, MaxHeight: 2160, VideoBitrate: "15000k", Label: "4K (Cine)"},
}

// TranscodeResult contiene información sobre la transcodificación completada
type TranscodeResult struct {
	VideoName       string    `json:"video_name"`
	ManifestPath    string    `json:"manifest_path"`
	Qualities       []string  `json:"qualities"`
	Duration        float64   `json:"duration_seconds"`
	ProcessedAt     time.Time `json:"processed_at"`
	Codec           string    `json:"codec"`
	Encoder         string    `json:"encoder"`
	HLSManifest     string    `json:"hls_manifest,omitempty"`
	ThumbnailSprite string    `json:"thumbnail_sprite,omitempty"`
	ThumbnailVTT    string    `json:"thumbnail_vtt,omitempty"`
}

// Thumbnail grid geometry for the sprite + VTT. One 10x10 tile grid of 160x90
// thumbnails holds at most 100 samples. Short videos keep the 5s cadence
// (100 samples cover 500s); longer videos widen the sampling interval so the
// whole duration fits in the same single sprite without tiles outside the
// 1600x900 grid (see thumbnailIntervalSec).
const (
	thumbTileW     = 160
	thumbTileH     = 90
	thumbCols      = 10
	thumbRows      = 10
	thumbSampleSec = 5
)

// thumbnailIntervalSec returns the whole-second sampling interval shared by
// the WebVTT generator and the FFmpeg sprite pass. Durations up to 500s keep
// the original 5s interval; longer durations widen it to ceil(duration/100)
// seconds so the number of samples never exceeds the 10x10 grid capacity.
// Non-finite or non-positive durations fall back to the 5s interval.
func thumbnailIntervalSec(duration float64) int {
	if duration <= 0 || math.IsNaN(duration) || math.IsInf(duration, 0) {
		return thumbSampleSec
	}
	interval := int(math.Ceil(duration / float64(thumbCols*thumbRows)))
	if interval < thumbSampleSec {
		return thumbSampleSec
	}
	return interval
}

// formatVTTTimestamp renders seconds as a WebVTT timestamp (HH:MM:SS.mmm).
// Negative or zero values collapse to 00:00:00.000.
func formatVTTTimestamp(seconds float64) string {
	if seconds < 0 {
		seconds = 0
	}
	h := int(seconds / 3600)
	m := int(seconds/60) - h*60
	s := seconds - float64(h*3600+m*60)
	return fmt.Sprintf("%02d:%02d:%06.3f", h, m, s)
}

// GenerateThumbnailsVTT builds the WebVTT sprite pointer file for one video.
// It emits one cue per sample across [0, duration], using the same adaptive
// interval as the FFmpeg sprite pass (5s up to 500s, then widened so the
// 10x10 grid holds every cue). Pure Go, no FFmpeg involvement — callers write
// the result to disk in one syscall.
//
// Note: when duration is shorter than a single sample (duration < interval) we
// still emit exactly one cue covering [0, duration] so the player always has
// at least one tile to draw.
func GenerateThumbnailsVTT(duration float64) string {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")

	if duration <= 0 || math.IsNaN(duration) || math.IsInf(duration, 0) {
		// Edge case: zero/unknown-length source. Emit a single cue that just
		// points at tile (0,0); downstream code will never seek into it
		// because v.duration is also 0.
		b.WriteString(fmt.Sprintf("00:00:00.000 --> 00:00:00.000\n"))
		b.WriteString(fmt.Sprintf("thumbnails.jpg#xywh=0,0,%d,%d\n", thumbTileW, thumbTileH))
		return b.String()
	}

	interval := thumbnailIntervalSec(duration)
	// Number of samples that fit in the video. We always emit at least one
	// cue so the player has a tile for t=0, and cap at grid capacity as a
	// belt-and-braces guard for any floating-point edge case.
	samples := int(duration / float64(interval))
	if samples < 1 {
		samples = 1
	}
	if maxSamples := thumbCols * thumbRows; samples > maxSamples {
		samples = maxSamples
	}
	for i := 0; i < samples; i++ {
		startSec := float64(i) * float64(interval)
		endSec := startSec + float64(interval)
		if endSec > duration {
			endSec = duration
		}
		col := i % thumbCols
		row := i / thumbCols
		x := col * thumbTileW
		y := row * thumbTileH

		b.WriteString(fmt.Sprintf("%s --> %s\n",
			formatVTTTimestamp(startSec),
			formatVTTTimestamp(endSec),
		))
		b.WriteString(fmt.Sprintf("thumbnails.jpg#xywh=%d,%d,%d,%d\n",
			x, y, thumbTileW, thumbTileH,
		))
	}
	return b.String()
}

// HardwareDetector detecta qué aceleración por hardware está disponible
type HardwareDetector struct {
	VAAPI bool
	QSV   bool
	NVENC bool
}

// DetectHardware detecta la aceleración por hardware disponible
func DetectHardware() HardwareDetector {
	detector := HardwareDetector{}

	// Verificar VAAPI
	cmd := exec.Command("ffmpeg", "-hide_banner", "-encoders", "2>/dev/null")
	output, _ := cmd.Output()
	outputStr := string(output)

	if strings.Contains(outputStr, "h264_vaapi") || strings.Contains(outputStr, "hevc_vaapi") {
		vaCmd := exec.Command("vainfo")
		if vaCmd.Run() == nil {
			detector.VAAPI = true
		}
	}

	// Verificar QSV
	if strings.Contains(outputStr, "h264_qsv") {
		detector.QSV = true
	}

	// Verificar NVENC
	if strings.Contains(outputStr, "h264_nvenc") {
		detector.NVENC = true
	}

	return detector
}

// GetEncoderConfig devuelve la configuración del encoder basada en el hardware disponible
func GetEncoderConfig() EncoderConfig {
	available := AvailableEncoders()
	preferred := strings.ToLower(strings.TrimSpace(os.Getenv("STREAM_VIDEO_CODEC")))
	if preferred == "" {
		preferred = "auto"
	}

	candidates := []VideoCodec{CodecAV1, CodecH265, CodecH264}
	switch preferred {
	case "av1":
		candidates = []VideoCodec{CodecAV1, CodecH265, CodecH264}
	case "h265", "hevc":
		candidates = []VideoCodec{CodecH265, CodecAV1, CodecH264}
	case "h264", "avc":
		candidates = []VideoCodec{CodecH264, CodecAV1, CodecH265}
	case "auto":
	default:
		fmt.Printf("⚠️ STREAM_VIDEO_CODEC=%q no reconocido; usando auto\n", preferred)
	}

	for _, codec := range candidates {
		if config, ok := encoderForCodec(codec, available); ok {
			return config
		}
	}

	return EncoderConfig{Codec: CodecH264, Encoder: "libx264", DisplayName: "H.264 / AVC", BitrateRate: 1.0}
}

// AvailableEncoders devuelve los encoders de FFmpeg disponibles.
func AvailableEncoders() string {
	cmd := exec.Command("ffmpeg", "-hide_banner", "-encoders")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return ""
	}
	return string(output)
}

func encoderForCodec(codec VideoCodec, available string) (EncoderConfig, bool) {
	switch codec {
	case CodecAV1:
		if strings.Contains(available, "libsvtav1") {
			return EncoderConfig{Codec: CodecAV1, Encoder: "libsvtav1", DisplayName: "AV1", BitrateRate: 0.55}, true
		}
		if strings.Contains(available, "libaom-av1") {
			return EncoderConfig{Codec: CodecAV1, Encoder: "libaom-av1", DisplayName: "AV1", BitrateRate: 0.55}, true
		}
	case CodecH265:
		if strings.Contains(available, "libx265") {
			return EncoderConfig{Codec: CodecH265, Encoder: "libx265", DisplayName: "H.265 / HEVC", BitrateRate: 0.65}, true
		}
	case CodecH264:
		if strings.Contains(available, "libx264") {
			return EncoderConfig{Codec: CodecH264, Encoder: "libx264", DisplayName: "H.264 / AVC", BitrateRate: 1.0}, true
		}
	}
	return EncoderConfig{}, false
}

// GetVideoDuration obtiene la duración de un video en segundos
func GetVideoDuration(inputPath string) (string, error) {
	cmd := exec.Command("ffprobe",
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		inputPath,
	)
	output, err := cmd.Output()
	if err != nil {
		return "0", err
	}
	return strings.TrimSpace(string(output)), nil
}

// GetVideoResolution obtiene la resolución del video original
func GetVideoResolution(inputPath string) (int, int, error) {
	cmd := exec.Command("ffprobe",
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream=width,height",
		"-of", "csv=s=x:p=0",
		inputPath,
	)
	output, err := cmd.Output()
	if err != nil {
		return 0, 0, err
	}
	var w, h int
	fmt.Sscanf(strings.TrimSpace(string(output)), "%dx%d", &w, &h)
	return w, h, nil
}

// HasVideoStream valida que FFprobe pueda leer al menos un stream de video.
func HasVideoStream(inputPath string) error {
	cmd := exec.Command("ffprobe",
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream=codec_type",
		"-of", "default=noprint_wrappers=1:nokey=1",
		inputPath,
	)
	output, err := cmd.Output()
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(output)) != "video" {
		return fmt.Errorf("no se encontró un stream de video válido")
	}
	return nil
}

// SelectProfiles elige los perfiles de calidad adecuados según la resolución del video original
func SelectProfiles(width, height int) []QualityProfile {
	var selected []QualityProfile
	shortEdge := width
	if height < shortEdge {
		shortEdge = height
	}
	for _, profile := range QualityProfiles {
		targetShortEdge := profile.MaxHeight
		// La calidad se decide por el lado corto para soportar horizontal, vertical, cuadrado y ultrawide.
		if targetShortEdge <= (shortEdge + 10) {
			selected = append(selected, profile)
		}
	}
	// Si el video es muy pequeño, al menos incluir la calidad más baja
	if len(selected) == 0 {
		selected = append(selected, QualityProfiles[0])
	}
	return selected
}

func adjustedBitrate(profile QualityProfile, config EncoderConfig) string {
	var bitrateNum int
	fmt.Sscanf(profile.VideoBitrate, "%dk", &bitrateNum)
	if bitrateNum <= 0 {
		return profile.VideoBitrate
	}
	return fmt.Sprintf("%dk", int(float64(bitrateNum)*config.BitrateRate))
}

func dashScaleFilter(profile QualityProfile) string {
	landscapeWidth := profile.MaxWidth
	landscapeHeight := profile.MaxHeight
	portraitWidth := profile.MaxHeight
	portraitHeight := profile.MaxWidth
	return fmt.Sprintf(
		"scale=w='if(gte(iw,ih),%d,%d)':h='if(gte(iw,ih),%d,%d)':force_original_aspect_ratio=decrease:force_divisible_by=2:flags=lanczos",
		landscapeWidth,
		portraitWidth,
		landscapeHeight,
		portraitHeight,
	)
}

func appendCodecOptions(args []string, streamIndex int, profile QualityProfile, config EncoderConfig, videoBitrate string, maxRate string, bufSize string) []string {
	args = append(args,
		fmt.Sprintf("-c:v:%d", streamIndex), config.Encoder,
		fmt.Sprintf("-b:v:%d", streamIndex), videoBitrate,
		"-filter:v:"+fmt.Sprintf("%d", streamIndex), dashScaleFilter(profile),
		fmt.Sprintf("-g:v:%d", streamIndex), strconv.Itoa(transcodeGOPFrames),
	)

	switch config.Codec {
	case CodecAV1:
		args = append(args,
			fmt.Sprintf("-preset:v:%d", streamIndex), "8",
			fmt.Sprintf("-svtav1-params:v:%d", streamIndex), "rc=1",
			fmt.Sprintf("-pix_fmt:v:%d", streamIndex), "yuv420p",
		)
	case CodecH265:
		args = append(args,
			fmt.Sprintf("-maxrate:v:%d", streamIndex), maxRate,
			fmt.Sprintf("-bufsize:v:%d", streamIndex), bufSize,
			fmt.Sprintf("-preset:v:%d", streamIndex), "fast",
			fmt.Sprintf("-crf:v:%d", streamIndex), "24",
			fmt.Sprintf("-tag:v:%d", streamIndex), "hvc1",
			fmt.Sprintf("-x265-params:v:%d", streamIndex), "scenecut=0:open-gop=0",
			fmt.Sprintf("-pix_fmt:v:%d", streamIndex), "yuv420p",
		)
	case CodecH264:
		h264Profile := "main"
		level := "4.0"
		// IMPLEMENTACIÓN DE CRF DINÁMICO:
		// Para 1080p usamos CRF 18 (Alta calidad), para el resto usamos 22
		// Esto optimiza el espacio sin sacrificar la experiencia en Full HD.
		crf := "22"
		if profile.Name == "1080p" {
			h264Profile = "high"
			level = "4.1"
			crf = "18"
		}
		args = append(args,
			fmt.Sprintf("-maxrate:v:%d", streamIndex), maxRate,
			fmt.Sprintf("-bufsize:v:%d", streamIndex), bufSize,
			fmt.Sprintf("-preset:v:%d", streamIndex), "fast",
			fmt.Sprintf("-profile:v:%d", streamIndex), h264Profile,
			fmt.Sprintf("-level:v:%d", streamIndex), level,
			fmt.Sprintf("-crf:v:%d", streamIndex), crf,
			fmt.Sprintf("-x264-params:v:%d", streamIndex), "nal-hrd=vbr",
			fmt.Sprintf("-pix_fmt:v:%d", streamIndex), "yuv420p",
		)
	}

	return args
}

// defaultTranscodeTimeout acota una llamada completa a TranscodeVideo para que
// un proceso FFmpeg colgado no bloquee un worker para siempre.
const defaultTranscodeTimeout = 2 * time.Hour

// maxTranscodeThreads limita el valor de -threads de FFmpeg para que varios
// workers concurrentes no agoten la CPU del host.
const maxTranscodeThreads = 4

// transcodeGOPFrames mantiene el GOP del encoder por encima del intervalo de
// keyframes forzados de 5s (-force_key_frames en transcodeVideoContext) para
// que ningún encoder adelante un keyframe extra (ej. 120 frames = 4s a 30fps
// generaba keyframes en 4s, 9s, 14s... además de los de 5s). 300 frames cubre
// 5s hasta 60fps y deja que el cadence forzado gobierne el GOP real.
const transcodeGOPFrames = 300

const (
	// Fases del pipeline: el encode DASH domina el costo (0-85%), el remux
	// HLS y el sprite de miniaturas completan el resto.
	dashProgressMax = 85
	hlsProgressDone = 93
)

// ffmpegProgressParser traduce las líneas key=value de `ffmpeg -progress
// pipe:1` (out_time_us/out_time_ms y progress) a porcentajes 0-100
// monótonos y acotados respecto de la duración del video.
type ffmpegProgressParser struct {
	durationUs  int64
	lastPercent int
}

func newFFmpegProgressParser(durationSeconds float64) *ffmpegProgressParser {
	var durationUs int64
	if durationSeconds > 0 {
		durationUs = int64(durationSeconds * 1e6)
	}
	return &ffmpegProgressParser{durationUs: durationUs, lastPercent: -1}
}

func (p *ffmpegProgressParser) ParseLine(line string) (int, bool) {
	line = strings.TrimSpace(line)
	key, value, ok := strings.Cut(line, "=")
	if !ok {
		return 0, false
	}
	key = strings.TrimSpace(key)
	value = strings.TrimSpace(value)

	var percent int
	switch key {
	case "out_time_us", "out_time_ms":
		// FFmpeg reporta ambos campos en microsegundos.
		if p.durationUs <= 0 {
			return 0, false
		}
		us, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return 0, false
		}
		switch {
		case us <= 0:
			percent = 0
		case us >= p.durationUs:
			percent = 100
		default:
			percent = int((us*100 + p.durationUs/2) / p.durationUs)
		}
	case "progress":
		if value != "end" {
			return 0, false
		}
		percent = 100
	default:
		return 0, false
	}

	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	if percent <= p.lastPercent {
		return 0, false
	}
	p.lastPercent = percent
	return percent, true
}

// progressReporter serializa y vuelve monótonas las notificaciones al
// callback de progreso, que puede invocarse desde la goroutine del scanner.
type progressReporter struct {
	mu         sync.Mutex
	last       int
	onProgress func(int)
}

func newProgressReporter(onProgress func(int)) *progressReporter {
	return &progressReporter{last: -1, onProgress: onProgress}
}

func (r *progressReporter) report(percent int) {
	if r == nil || r.onProgress == nil {
		return
	}
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if percent <= r.last {
		return
	}
	r.last = percent
	r.onProgress(percent)
}

func scaleProgress(percent, low, high int) int {
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	if high < low {
		high = low
	}
	return low + (percent*(high-low)+50)/100
}

// runFFmpegWithProgress ejecuta una pasada de FFmpeg manteniendo stderr en
// os.Stderr (preserva la salida de diagnóstico de errores) y parseando el
// stdout de `-progress pipe:1` cuando hay un reporter activo.
func runFFmpegWithProgress(ctx context.Context, args []string, parser *ffmpegProgressParser, low, high int, reporter *progressReporter) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.Stderr = os.Stderr
	if parser == nil || reporter == nil || reporter.onProgress == nil {
		cmd.Stdout = os.Stdout
		return cmd.Run()
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if percent, ok := parser.ParseLine(scanner.Text()); ok {
				reporter.report(scaleProgress(percent, low, high))
			}
		}
	}()
	// Drenar stdout antes de Wait (requisito de StdoutPipe); el proceso
	// cierra el pipe al terminar o al ser cancelado por ctx.
	<-done
	return cmd.Wait()
}

func transcodeThreadCount() int {
	threads := runtime.NumCPU()
	if threads > maxTranscodeThreads {
		threads = maxTranscodeThreads
	}
	if threads < 1 {
		threads = 1
	}
	return threads
}

// TranscodeVideo procesa un video a DASH con múltiples calidades.
// La llamada completa está acotada por defaultTranscodeTimeout.
func TranscodeVideo(inputPath string, outputDir string) (*TranscodeResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultTranscodeTimeout)
	defer cancel()
	return transcodeVideoContext(ctx, inputPath, outputDir)
}

// TranscodeVideoWithProgress ejecuta el pipeline completo (DASH, HLS y
// miniaturas) y notifica el progreso estimado 0-100 mediante onProgress.
// Las actualizaciones son monótonas y seguras para uso concurrente; ctx
// cancela el trabajo y el timeout por trabajo sigue acotado.
func TranscodeVideoWithProgress(ctx context.Context, inputPath, outputDir string, onProgress func(int)) (*TranscodeResult, error) {
	jobCtx, cancel := context.WithTimeout(ctx, defaultTranscodeTimeout)
	defer cancel()
	return transcodeVideoContextWithProgress(jobCtx, inputPath, outputDir, onProgress)
}

// transcodeJob añade el timeout por trabajo respetando la cancelación de la cola.
func transcodeJob(ctx context.Context, inputPath, outputDir string, onProgress func(int)) (*TranscodeResult, error) {
	return TranscodeVideoWithProgress(ctx, inputPath, outputDir, onProgress)
}

// transcodeVideoContext ejecuta el pipeline DASH/HLS/miniaturas hasta terminar
// o hasta que ctx se cancele. Cada pasada de FFmpeg usa exec.CommandContext
// para que la cancelación termine el proceso hijo.
func transcodeVideoContext(ctx context.Context, inputPath string, outputDir string) (*TranscodeResult, error) {
	return transcodeVideoContextWithProgress(ctx, inputPath, outputDir, nil)
}

func transcodeVideoContextWithProgress(ctx context.Context, inputPath string, outputDir string, onProgress func(int)) (*TranscodeResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("transcodificación cancelada: %w", err)
	}

	// Resolver ambas rutas a absolutas evita que los muxers/demuxers de
	// FFmpeg dupliquen directorios relativos dentro de los manifests (#28).
	absInputPath, err := filepath.Abs(inputPath)
	if err != nil {
		return nil, fmt.Errorf("error resolviendo ruta de entrada: %w", err)
	}
	absOutputDir, err := filepath.Abs(outputDir)
	if err != nil {
		return nil, fmt.Errorf("error resolviendo directorio de salida: %w", err)
	}
	inputPath = absInputPath
	outputDir = absOutputDir

	startTime := time.Now()

	// Detectar hardware disponible
	hw := DetectHardware()
	encoderConfig := GetEncoderConfig()

	if hw.VAAPI {
		fmt.Printf("🟡 VAAPI detectado; usando encoder de software para compatibilidad DASH multi-stream\n")
	} else if hw.QSV {
		fmt.Printf("🟡 QSV detectado; usando encoder de software para compatibilidad DASH multi-stream\n")
	} else if hw.NVENC {
		fmt.Printf("🟡 NVENC detectado; usando encoder de software para compatibilidad DASH multi-stream\n")
	} else {
		fmt.Printf("🔴 Usando CPU (%s)\n", encoderConfig.Encoder)
	}
	fmt.Printf("🎞️ Codec de salida: %s (%s)\n", encoderConfig.DisplayName, encoderConfig.Encoder)

	// Limpiar directorio de salida si existe
	if _, err := os.Stat(outputDir); err == nil {
		fmt.Printf("🗑️ Limpiando directorio existente: %s\n", outputDir)
		if err := os.RemoveAll(outputDir); err != nil {
			return nil, fmt.Errorf("error limpiando directorio: %w", err)
		}
	}

	// Crear directorio de salida
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return nil, fmt.Errorf("error creando directorio de salida: %w", err)
	}

	// Obtener resolución del video original
	width, height, err := GetVideoResolution(inputPath)
	if err != nil {
		fmt.Printf("⚠️  No se pudo detectar resolución, usando todos los perfiles: %v\n", err)
		width, height = 1920, 1080
	}
	fmt.Printf("📐 Resolución original: %dx%d\n", width, height)

	// Seleccionar perfiles adecuados
	profiles := SelectProfiles(width, height)
	fmt.Printf("🎯 Perfiles seleccionados: %d variantes\n", len(profiles))

	// Duración única para progreso, VTT y resultado.
	duration := 0.0
	if durationText, err := GetVideoDuration(inputPath); err == nil {
		duration, _ = strconv.ParseFloat(durationText, 64)
	}
	reporter := newProgressReporter(onProgress)
	progressParser := newFFmpegProgressParser(duration)

	// Construir argumentos de FFmpeg
	args := []string{}

	args = append(args,
		"-i", inputPath,
		"-y", // Sobrescribir sin preguntar
	)

	// 1. Añadir flujos de VIDEO (Múltiples calidades)
	for i, p := range profiles {
		// Parseamos el bitrate para cálculos de VBV (Buffer Verifier)
		var bitrateNum int
		videoBitrate := adjustedBitrate(p, encoderConfig)
		fmt.Sscanf(videoBitrate, "%dk", &bitrateNum)

		// VBV con más margen para evitar underflow en escenas de acción
		maxRate := fmt.Sprintf("%dk", int(float64(bitrateNum)*1.5)) // 50% de margen (antes era 20%)
		bufSize := fmt.Sprintf("%dk", bitrateNum*3)                 // Buffer de 3s (antes era 2s)

		// Optimización específica para 1080p (mayor calidad)
		if p.Name == "1080p" && encoderConfig.Codec == CodecH264 {
			maxRate = "6000k"
			bufSize = "12000k"
		}

		args = append(args,
			"-map", "0:v:0",
		)
		args = appendCodecOptions(args, i, p, encoderConfig, videoBitrate, maxRate, bufSize)
	}

	// 2. Añadir flujo de AUDIO ÚNICO (Master Audio)
	// Usamos un solo flujo de audio para todas las calidades para evitar cortes al cambiar de resolución
	args = append(args,
		"-map", "0:a:0?",
		"-c:a:0", "aac",
		"-b:a:0", "128k",
		"-maxrate:a:0", "128k", // CBR Audio (Clave para evitar micro-cortes)
		"-bufsize:a:0", "128k",
		"-ar:0", "48000", // 48kHz (División perfecta para segmentos de 5s)
		"-ac:0", "2",
		"-af", "aresample=async=1:first_pts=0", // Alineación de audio al tiempo cero
	)

	// Opciones globales de encoding (para calidad pro y concurrencia)
	args = append(args,
		"-threads", strconv.Itoa(transcodeThreadCount()),
		"-force_key_frames", "expr:gte(t,n_forced*5)", // Keyframe basado en tiempo real
		"-sc_threshold", "0", // Desactivar detección de cambio de escena
		"-avoid_negative_ts", "make_zero",
		"-map_metadata", "-1",
		"-movflags", "+faststart",
	)

	// Configuración DASH (Nivel Pro)
	args = append(args,
		"-f", "dash",
		"-seg_duration", "5",
		"-index_correction", "1",
		"-use_timeline", "1",
		"-use_template", "1",
		"-dash_segment_type", "mp4", // Asegura formato compatible sin cabeceras extra
		"-init_seg_name", "init-$RepresentationID$.m4s",
		"-media_seg_name", "chunk-$RepresentationID$-$Number%05d$.m4s",
		"-adaptation_sets", "id=0,streams=v id=1,streams=a",
	)
	if onProgress != nil {
		args = append(args, "-progress", "pipe:1")
	}
	args = append(args, filepath.Join(outputDir, "manifest.mpd"))

	fmt.Printf("🎬 Iniciando transcodificación de %s...\n", filepath.Base(inputPath))
	fmt.Printf("   🎵 Audio: Master Audio AAC 128kbps (Continuo)\n")
	for _, p := range profiles {
		fmt.Printf("   📺 %s (%s) - Video: %s\n", p.Name, p.Label, adjustedBitrate(p, encoderConfig))
	}

	if err := runFFmpegWithProgress(ctx, args, progressParser, 0, dashProgressMax, reporter); err != nil {
		return nil, fmt.Errorf("error en transcodificación: %w", err)
	}
	reporter.report(dashProgressMax)

	// Pass 2: HLS muxer (remux only, no re-encode).
	// Reads the DASH encoded ladder from disk and rewraps it as HLS
	// (.m3u8 + .ts segments) so iOS Safari can play the same encoded
	// content via Shaka's HLS engine. See decision A2.
	// -hls_time matches the 5s DASH segment/keyframe cadence: measured with
	// -hls_time 6 the HLS muxer waited for the next keyframe and emitted a
	// ~9s first segment (slow-network startup penalty) instead of ~5s.
	hlsManifestPath := filepath.Join(outputDir, "master.m3u8")
	hlsArgs := []string{
		"-y",
		"-i", filepath.Join(outputDir, "manifest.mpd"),
		"-c", "copy",
		"-f", "hls",
		"-hls_time", "5",
		"-hls_segment_filename", filepath.Join(outputDir, "seg-%03d.ts"),
		"-master_pl_name", "master.m3u8",
		hlsManifestPath,
	}
	hlsCmd := exec.CommandContext(ctx, "ffmpeg", hlsArgs...)
	hlsCmd.Stderr = os.Stderr
	hlsCmd.Stdout = os.Stdout
	fmt.Printf("📺 Generando HLS (remux desde DASH encoded ladder)...\n")
	if err := hlsCmd.Run(); err != nil {
		return nil, fmt.Errorf("error en pass HLS: %w", err)
	}
	reporter.report(hlsProgressDone)

	elapsed := time.Since(startTime)
	fmt.Printf("✅ Transcodificación completada en %s\n", elapsed.Round(time.Second))

	// Pass 3: thumbnail sprite (160x90 tiles in a 10x10 grid).
	// Reads the ORIGINAL input path (not the DASH .m4s segments): those are
	// non-seekable media fragments without their init.mp4, and the source
	// is local so the I/O cost is negligible. -update 1 makes the image2
	// muxer overwrite the single file (default would be thumbnails.jpg,
	// thumb0001.jpg, ...).
	//
	// Filter chain (fixes the ffmpeg 8 thumbnail-pass failure):
	//   - fps=1/<interval> BEFORE tile: each tile n holds the sample at
	//     t=interval*n, aligned with GenerateThumbnailsVTT cues. The old
	//     `thumbnail,scale,fps,tile` order emitted zero frames there on
	//     ffmpeg 8 (exit 234). <interval> comes from thumbnailIntervalSec so
	//     long videos widen the cadence and stay inside the 10x10 grid.
	//   - format=yuvj420p: ffmpeg 8's mjpeg encoder rejects limited-range
	//     yuv420p ("Non full-range YUV is non-standard"), which is exactly
	//     what ordinary yuv420p uploads produce; full-range YUV is the
	//     native JPEG format and works on older ffmpeg too.
	// Pass-3 is sequential and runs after the HLS pass for now (simpler
	// rollout); the design's full async decoupled pipeline is out of scope
	// for PR #2 (see task 2.1 notes — "do not block segment serving on
	// thumbnail completion" is deferred to a follow-up).
	thumbSpritePath := filepath.Join(outputDir, "thumbnails.jpg")
	thumbInterval := thumbnailIntervalSec(duration)
	thumbFilter := fmt.Sprintf("fps=1/%d,scale=%d:%d,tile=%dx%d,format=yuvj420p",
		thumbInterval, thumbTileW, thumbTileH, thumbCols, thumbRows)
	thumbArgs := []string{
		"-y",
		"-i", inputPath,
		"-vf", thumbFilter,
		"-frames:v", "1",
		"-update", "1",
		thumbSpritePath,
	}
	thumbCmd := exec.CommandContext(ctx, "ffmpeg", thumbArgs...)
	thumbCmd.Stderr = os.Stderr
	thumbCmd.Stdout = os.Stdout
	fmt.Printf("🖼️  Generando sprite de miniaturas (10x10 tiles @ 1/%ds)...\n", thumbInterval)
	if err := thumbCmd.Run(); err != nil {
		return nil, fmt.Errorf("error en pass thumbnails: %w", err)
	}

	// Pass 3b: WebVTT pointer file. Pure Go: emit a string and write it in
	// one syscall. We derive duration from the source so the last cue is
	// clamped to actual content length (avoids a 5s overlap past EOF).
	thumbVTTPath := filepath.Join(outputDir, "thumbnails.vtt")
	vttBody := GenerateThumbnailsVTT(duration)
	if err := os.WriteFile(thumbVTTPath, []byte(vttBody), 0o644); err != nil {
		return nil, fmt.Errorf("error escribiendo thumbnails.vtt: %w", err)
	}

	// Obtener nombres de calidades
	qualityNames := make([]string, len(profiles))
	for i, p := range profiles {
		qualityNames[i] = p.Name
	}
	reporter.report(100)

	return &TranscodeResult{
		VideoName:       filepath.Base(inputPath),
		ManifestPath:    filepath.Join(outputDir, "manifest.mpd"),
		Qualities:       qualityNames,
		Duration:        duration,
		ProcessedAt:     time.Now(),
		Codec:           string(encoderConfig.Codec),
		Encoder:         encoderConfig.Encoder,
		HLSManifest:     hlsManifestPath,
		ThumbnailSprite: thumbSpritePath,
		ThumbnailVTT:    thumbVTTPath,
	}, nil
}
