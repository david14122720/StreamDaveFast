# 🚀 Consejos para Mejorar StreamDaveFast

Sugerencias para aumentar la velocidad, la compatibilidad y el rendimiento general del proyecto.

> Estado: ✅ implementado · ⏳ pendiente

## 1. Compatibilidad Universal
- ✅ **Soporte HLS:** Implementado con un pass de remux `-c copy` desde el ladder DASH (`master.m3u8` + `seg-*.ts`), cache LRU compartido y detección de iOS Safari en el frontend.
- ✅ **Codecs Modernos:** Implementado con `STREAM_VIDEO_CODEC=auto|av1|h265|h264`; en `auto` intenta AV1 (`libsvtav1`/`libaom-av1`), luego H.265 (`libx265`) y finalmente H.264 (`libx264`).

## 2. Optimización de Entrega (Velocidad de Red)
- ⏳ **HTTP/3 y QUIC:** Implementar HTTP/3 en el servidor de Go para reducir la latencia de conexión y mejorar la estabilidad en redes móviles.
- ⏳ **Compresión Brotli:** Usar Brotli para comprimir manifiestos `.mpd` y activos estáticos (`.js`, `.css`); hoy existe middleware gzip.
- ⏳ **CDN Integration:** Integrar un sistema de Edge Caching (ej. Cloudflare o Nginx) para distribuir la carga de entrega de segmentos (opcional en red local).

## 3. Rendimiento del Backend y Procesamiento
- ✅ **Zero-Copy Serving:** La cache en RAM sirve los segmentos directamente desde memoria y el fallback usa `http.ServeFile` (sendfile) para evitar copias innecesarias.
- ⏳ **Transcodificación Paralela:** Segmentar la transcodificación de un mismo video en trozos temporales para procesarlos concurrentemente en múltiples núcleos de CPU/GPU.
- ✅ **Optimización de Memoria:** Implementado un buffer pool con `sync.Pool` en Go para reutilizar buffers de memoria y reducir la presión sobre el Garbage Collector (GC).

## 4. Experiencia de Usuario (Frontend)
- ✅ **Previsualización de Miniaturas:** Implementado con un sprite JPEG 10×10 (`thumbnails.jpg`, 1 frame cada 5s) y un WebVTT generado por Go (`thumbnails.vtt`), consumido por Shaka Player al pasar el ratón por la barra de tiempo.
- ⏳ **Web Workers:** Mover la lógica de estadísticas y monitoreo del buffer a Web Workers para liberar el hilo principal de la UI.
