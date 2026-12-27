// ============================================================
        // StreamDaveFast Ultra – Shaka Player + Adaptive Bitrate Engine
        // ============================================================

        let shakaPlayer = null;
        let currentVideoIndex = -1;
        let videoList = [];
        let playbackSpeed = 1;
        const speeds = [0.5, 0.75, 1, 1.25, 1.5, 2];

        // T4: estado de cola/SSE, aleatorio y PiP
        let shuffleEnabled = false;
        let shuffleOrder = [];
        let shufflePos = 0;
        let eventSource = null;
        let sseRetryTimer = null;
        let jobStatuses = new Map();
        let hasJobSnapshot = false;
        let previousPendingJobs = 0;
        let processAllActive = false;

        // PR #2: thumbnail track state. Populated by addThumbnailsTrack()
        // after each successful load(); null when the current video has no
        // sprite (so the hover handler short-circuits).
        let thumbTrackId = null;
        let thumbSpriteUrl = null;

        // DOM Elements
        const v = document.getElementById('video');
        const playBtn = document.getElementById('playBtn');
        const backBtn = document.getElementById('backBtn');
        const forwardBtn = document.getElementById('forwardBtn');
        const prevBtn = document.getElementById('prevBtn');
        const nextBtn = document.getElementById('nextBtn');
        const volumeBtn = document.getElementById('volumeBtn');
        const volumeSlider = document.getElementById('volumeSlider');
        const fullscreenBtn = document.getElementById('fullscreenBtn');
        const speedBtn = document.getElementById('speedBtn');
        const overlay = document.getElementById('overlay');
        const progressBar = document.getElementById('progressBar');
        const progressFill = document.getElementById('progressFill');
        const previewTooltip = document.getElementById('previewTooltip');
        const progressBuffer = document.getElementById('progressBuffer');
        const currentTimeEl = document.getElementById('currentTime');
        const durationEl = document.getElementById('duration');
        const qualityBadge = document.getElementById('qualityBadge');
        const playlistItems = document.getElementById('playlistItems');
        const videoCount = document.getElementById('videoCount');
        const nowPlayingTitle = document.getElementById('nowPlayingTitle');
        const nowPlayingQuality = document.getElementById('nowPlayingQuality');
        const nowPlayingBitrate = document.getElementById('nowPlayingBitrate');
        const nowPlayingBuffer = document.getElementById('nowPlayingBuffer');
        const bufferingIndicator = document.getElementById('bufferingIndicator');
        const uploadZone = document.getElementById('uploadZone');
        const uploadBtn = document.getElementById('uploadBtn');
        const processAllBtn = document.getElementById('processAllBtn');
        const refreshBtn = document.getElementById('refreshBtn');
        const fileInput = document.getElementById('fileInput');
        const qualityBtn = document.getElementById('qualityBtn');
        const qualityMenu = document.getElementById('qualityMenu');
        const videoWrapper = document.getElementById('videoWrapper');
        const pipBtn = document.getElementById('pipBtn');
        const playAllBtn = document.getElementById('playAllBtn');
        const shuffleBtn = document.getElementById('shuffleBtn');
        const helpBtn = document.getElementById('helpBtn');
        const shortcutsModal = document.getElementById('shortcutsModal');
        const shortcutsCloseBtn = document.getElementById('shortcutsCloseBtn');
        const pipSupported = !!(document.pictureInPictureEnabled && typeof v.requestPictureInPicture === 'function');

        // Stats
        const statsQuality = document.getElementById('statsQuality');
        const statsBitrate = document.getElementById('statsBitrate');
        const statsBuffer = document.getElementById('statsBuffer');
        const statsDropped = document.getElementById('statsDropped');

        // ================ INIT ================
        async function initApp() {
            initEventSource();
            shaka.polyfill.installAll();
            if (!shaka.Player.isBrowserSupported()) {
                showToast('Tu navegador no soporta Shaka Player', 'error');
                return;
            }
            await initShakaPlayer();
            await loadPlaylist();
        }

        async function initShakaPlayer() {
            // Shaka 5.0: el constructor ya no acepta mediaElement; hay que usar attach().
            shakaPlayer = new shaka.Player();
            await shakaPlayer.attach(v);

            // Configuración profesional para streaming estable.
            // El bloque manifest anterior estaba duplicado y el segundo sobreescribía
            // al primero; consolidado en uno solo con los valores más resilientes.
            shakaPlayer.configure({
                streaming: {
                    bufferingGoal: 20,            // Reducido a 20s para estabilidad en 1080p
                    rebufferingGoal: 4,           // 4s para reanudar
                    bufferBehind: 15,             // Limpia buffer antiguo para liberar RAM
                    retryParameters: {
                        maxAttempts: 3,
                        baseDelay: 1000,
                        backoffFactor: 2,
                    },
                    gapDetectionThreshold: 0.3,
                },
                manifest: {
                    retryParameters: {
                        maxAttempts: 4,
                        baseDelay: 1000,
                        backoffFactor: 2,
                    },
                    dash: {
                        ignoreMinBufferTime: true,        // Arranque rápido
                    },
                },
                abr: {
                    enabled: true,
                    defaultBandwidthEstimate: 500000,
                    switchInterval: 1,                  // Cambio instantáneo de calidad cada 1s
                    bandwidthUpgradeTarget: 0.85,       // Necesita 85% del bitrate para subir calidad
                    bandwidthDowngradeTarget: 0.5,      // Baja calidad si cae al 50%
                },
            });

            shakaPlayer.addEventListener('error', onShakaError);
            shakaPlayer.addEventListener('adaptation', onAdaptation);
            shakaPlayer.addEventListener('variantchanged', onAdaptation);
            shakaPlayer.addEventListener('buffering', onBuffering);
        }

        // ================ PLAYLIST ================
        async function loadPlaylist() {
            try {
                const response = await fetch('/api/videos');
                const data = await response.json();
                videoList = Array.isArray(data) ? data : [];
                shuffleOrder = [];
                shufflePos = 0;

                renderPlaylist();

                if (videoList.length === 0) {
                    currentVideoIndex = -1;
                    return;
                }

                // Auto-cargar el primer video
                selectVideo(0);
            } catch (e) {
                console.error('Error cargando playlist:', e);
                showToast('Error cargando la biblioteca de videos', 'error');
            }
        }

        function renderEmptyPlaylist() {
            const empty = document.createElement('div');
            empty.style.cssText = 'padding: 40px 20px; text-align: center; color: var(--text-muted);';
            const icon = document.createElement('i');
            icon.className = 'fas fa-video-slash';
            icon.style.cssText = 'font-size: 24px; margin-bottom: 10px; display: block;';
            const text = document.createElement('p');
            text.textContent = 'No hay videos. Sube uno para comenzar.';
            empty.appendChild(icon);
            empty.appendChild(text);
            return empty;
        }

        function updateActivePlaylistItem() {
            playlistItems.querySelectorAll('.playlist-item').forEach((el, i) => {
                el.classList.toggle('active', i === currentVideoIndex);
            });
        }

        function renderPlaylist() {
            playlistItems.innerHTML = '';

            if (!videoList || videoList.length === 0) {
                playlistItems.appendChild(renderEmptyPlaylist());
                videoCount.textContent = '0';
                return;
            }

            videoList.forEach((video, index) => {
                playlistItems.appendChild(createPlaylistItem(video, index));
            });
            videoCount.textContent = videoList.length;
            updateActivePlaylistItem();
        }

        function createPlaylistItem(video, index) {
            const item = document.createElement('div');
            item.className = 'playlist-item';

            const iconClass = video.is_processed ? 'dash' : 'raw';
            const iconName = video.is_processed ? 'fa-bolt' : 'fa-film';
            const codecLabel = video.codec ? video.codec.toUpperCase().replace('H265', 'H.265').replace('H264', 'H.264') : '';
            const tagText = video.is_processed ? (codecLabel || 'DASH') : 'RAW';
            const tagClass = video.is_processed ? 'dash' : 'raw';
            const resolution = video.width && video.height ? `${video.width}×${video.height}` : '';
            const metaParts = video.is_processed
                ? ['Adaptativo', 'Multi-calidad', codecLabel].filter(Boolean)
                : [formatFileSize(video.size), resolution].filter(Boolean);
            const meta = metaParts.join(' · ');

            // --- Info section (DOM API: los datos del video nunca se parsean como HTML) ---
            const infoDiv = document.createElement('div');
            infoDiv.className = 'playlist-item-info';

            const nameDiv = document.createElement('div');
            nameDiv.className = 'playlist-item-name';
            nameDiv.textContent = video.name || '';

            const metaDiv = document.createElement('div');
            metaDiv.className = 'playlist-item-meta';
            const tagSpan = document.createElement('span');
            tagSpan.className = `tag ${tagClass}`;
            tagSpan.textContent = tagText;
            metaDiv.appendChild(tagSpan);
            if (meta) {
                metaDiv.appendChild(document.createTextNode(meta));
            }

            infoDiv.appendChild(nameDiv);
            infoDiv.appendChild(metaDiv);

            // --- Icon section ---
            const iconDiv = document.createElement('div');
            iconDiv.className = `playlist-item-icon ${iconClass}`;
            iconDiv.innerHTML = `<i class="fas ${iconName}"></i>`;

            // --- Actions section (built programmatically, NO innerHTML for buttons) ---
            const actionsDiv = document.createElement('div');
            actionsDiv.className = 'playlist-actions';

            if (!video.is_processed) {
                const processBtn = document.createElement('button');
                processBtn.className = 'process-btn';
                processBtn.title = 'Procesar a DASH';
                processBtn.innerHTML = '<i class="fas fa-wand-magic-sparkles"></i>';
                processBtn.addEventListener('click', (e) => {
                    e.stopPropagation();
                    processVideo(video.file_name);
                });
                actionsDiv.appendChild(processBtn);
            }

            const deleteBtn = document.createElement('button');
            deleteBtn.className = 'delete-btn';
            deleteBtn.title = 'Eliminar video';
            deleteBtn.innerHTML = '<i class="fas fa-trash-can"></i>';
            deleteBtn.addEventListener('click', (e) => {
                e.stopPropagation();
                deleteVideo(video.file_name, index);
            });
            actionsDiv.appendChild(deleteBtn);

            item.appendChild(iconDiv);
            item.appendChild(infoDiv);
            item.appendChild(actionsDiv);

            item.addEventListener('click', () => selectVideo(index));
            return item;
        }

        // ================ VIDEO LOADING ================
        async function selectVideo(index) {
            if (index < 0 || index >= videoList.length) return;

            currentVideoIndex = index;
            const video = videoList[index];

            // Update playlist UI
            updateActivePlaylistItem();

            // Update now playing
            nowPlayingTitle.textContent = video.name;

            // En mobile, scrollear suavemente al player
            if (window.innerWidth < 768) {
                document.querySelector('.player-section')?.scrollIntoView({
                    behavior: 'smooth', block: 'start'
                });
            }

            try {
                if (video.is_processed && video.manifest_url) {
                    // PR #2: clear stale thumbnail state from the previous
                    // selection. Without this the mousemove handler could
                    // briefly query the old track while the new one is
                    // being added (Shaka's addThumbnailsTrack is async
                    // and resolves after a fetch).
                    thumbTrackId = null;
                    thumbSpriteUrl = null;
                    previewTooltip.classList.remove('visible');

                    // iOS Safari (and other WebKit-only browsers) can't play DASH
                    // reliably; route them to the HLS variant produced by the second
                    // ffmpeg pass. The third-party iOS browsers (CriOS/FxiOS/EdgiOS)
                    // ship their own engines and DO support DASH, so we exclude them.
                    // navigator.platform is deprecated — use userAgent only.
                    const isIOS = /iP(hone|ad|od)/.test(navigator.userAgent)
                        && !/CriOS|FxiOS|EdgiOS/.test(navigator.userAgent);
                    const rawManifestUrl = isIOS
                        ? video.manifest_url.replace(/manifest\.mpd$/, 'master.m3u8')
                        : video.manifest_url;
                    // Cargar DASH con Shaka Player
                    const manifestUrl = encodeURI(rawManifestUrl);
                    await shakaPlayer.load(manifestUrl);

                    // PR #2: WebVTT thumbnail sprite. Must be called AFTER
                    // load() resolves — Shaka throws CONTENT_NOT_LOADED
                    // otherwise. Both DASH and HLS manifests live next to a
                    // sibling thumbnails.vtt, so we derive the URL with the
                    // same string-replace trick used for the manifest swap.
                    // Failures are non-fatal: a missing sprite just hides the
                    // hover preview.
                    try {
                        const thumbVttUrl = encodeURI(
                            rawManifestUrl.replace(/master\.m3u8$/, 'thumbnails.vtt')
                                .replace(/manifest\.mpd$/, 'thumbnails.vtt')
                        );
                        const thumbTrack = await shakaPlayer.addThumbnailsTrack(
                            thumbVttUrl, 'text/vtt'
                        );
                        if (thumbTrack && thumbTrack.id) {
                            thumbTrackId = thumbTrack.id;
                            // The sprite URL Shaka uses internally is the
                            // one referenced by the VTT cues (we point at
                            // thumbnails.jpg); the preview handler reads it
                            // via shakaPlayer.getThumbnailSprite().
                            thumbSpriteUrl = shakaPlayer.getThumbnailSprite
                                ? shakaPlayer.getThumbnailSprite()
                                : thumbVttUrl.replace(/thumbnails\.vtt$/, 'thumbnails.jpg');
                        }
                    } catch (thumbErr) {
                        console.warn('Thumbnails not available:', thumbErr);
                        // Non-fatal: continue playback without preview.
                    }

                    qualityBadge.innerHTML = '<i class="fas fa-signal"></i> Auto';
                    const formatLabel = isIOS ? 'HLS (iOS)' : 'DASH Adaptativo';
                    showToast(`Reproduciendo: ${video.name} (${formatLabel})`, 'success');
                } else {
                    // Cargar video directo (encode URI para nombres con espacios)
                    await shakaPlayer.unload();
                    const directUrl = encodeURI(video.direct_url);
                    v.src = directUrl;
                    v.load();
                    qualityBadge.innerHTML = '<i class="fas fa-film"></i> Directo';
                    showToast(`Reproduciendo: ${video.name} (archivo directo)`, 'info');
                }
                play();
            } catch (e) {
                console.error('Error cargando video:', e);
                showToast(`Error al cargar: ${video.name}`, 'error');
            }
        }

        // ================ PLAYBACK CONTROLS ================
        const fmt = t => {
            if (!t || isNaN(t)) return '0:00';
            const h = Math.floor(t / 3600);
            const m = Math.floor((t % 3600) / 60);
            const s = Math.floor(t % 60);
            if (h > 0) return `${h}:${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`;
            return `${m}:${String(s).padStart(2, '0')}`;
        };

        const setIcon = (el, icon) => el.innerHTML = `<i class="fas fa-${icon}"></i>`;

        function play() {
            v.play();
            setIcon(playBtn, 'pause');
            overlay.style.display = 'none';
            videoWrapper.classList.remove('paused');
            showControls();
        }

        function pause() {
            v.pause();
            setIcon(playBtn, 'play');
            overlay.style.display = 'flex';
            videoWrapper.classList.add('paused');
            showControls();
        }

        function toggle() {
            v.paused ? play() : pause();
        }

        function stop() {
            v.pause();
            v.currentTime = 0;
            setIcon(playBtn, 'play');
            overlay.style.display = 'flex';
        }

        function buildShuffleOrder(startIndex) {
            const indices = videoList.map((_, i) => i);
            for (let i = indices.length - 1; i > 0; i--) {
                const j = Math.floor(Math.random() * (i + 1));
                [indices[i], indices[j]] = [indices[j], indices[i]];
            }
            if (startIndex >= 0 && startIndex < videoList.length) {
                const pos = indices.indexOf(startIndex);
                if (pos > 0) {
                    indices.splice(pos, 1);
                    indices.unshift(startIndex);
                }
            }
            shuffleOrder = indices;
            shufflePos = 0;
        }

        function ensureShuffleOrder() {
            if (!shuffleEnabled) return;
            if (!shuffleOrder.length || shuffleOrder.length !== videoList.length) {
                const start = (currentVideoIndex >= 0 && currentVideoIndex < videoList.length) ? currentVideoIndex : 0;
                buildShuffleOrder(start);
                return;
            }
            const pos = shuffleOrder.indexOf(currentVideoIndex);
            if (pos !== -1) {
                shufflePos = pos;
            } else if (currentVideoIndex >= 0 && currentVideoIndex < videoList.length) {
                buildShuffleOrder(currentVideoIndex);
            } else {
                shufflePos = -1;
            }
        }

        function hasNextVideo() {
            if (!videoList.length) return false;
            if (!shuffleEnabled) return currentVideoIndex < videoList.length - 1;
            ensureShuffleOrder();
            return shufflePos < shuffleOrder.length - 1;
        }

        function playNext() {
            if (!videoList.length) return;
            if (shuffleEnabled) {
                ensureShuffleOrder();
                const nextPos = shufflePos + 1;
                if (nextPos < shuffleOrder.length) {
                    shufflePos = nextPos;
                    selectVideo(shuffleOrder[shufflePos]);
                }
                return;
            }
            if (currentVideoIndex < videoList.length - 1) {
                selectVideo(currentVideoIndex + 1);
            }
        }

        function playPrev() {
            if (!videoList.length) return;
            if (shuffleEnabled) {
                ensureShuffleOrder();
                const prevPos = shufflePos - 1;
                if (prevPos >= 0) {
                    shufflePos = prevPos;
                    selectVideo(shuffleOrder[shufflePos]);
                }
                return;
            }
            if (currentVideoIndex > 0) {
                selectVideo(currentVideoIndex - 1);
            }
        }

        function playAll() {
            if (!videoList.length) {
                showToast('No hay videos para reproducir', 'info');
                return;
            }
            let startIndex = 0;
            if (currentVideoIndex >= 0 && currentVideoIndex < videoList.length) {
                startIndex = currentVideoIndex;
            } else {
                const pendingIndex = videoList.findIndex(video => !video.is_processed);
                startIndex = pendingIndex >= 0 ? pendingIndex : 0;
            }
            if (shuffleEnabled) {
                buildShuffleOrder(startIndex);
            } else {
                shuffleOrder = [];
                shufflePos = 0;
            }
            selectVideo(startIndex);
            showToast(`Reproduciendo toda la biblioteca (${videoList.length} videos)`, 'info');
        }

        function updateShuffleButton() {
            shuffleBtn.classList.toggle('active', shuffleEnabled);
            shuffleBtn.setAttribute('aria-pressed', shuffleEnabled ? 'true' : 'false');
            shuffleBtn.title = shuffleEnabled ? 'Aleatorio activado' : 'Orden aleatorio';
        }

        function toggleShuffle() {
            shuffleEnabled = !shuffleEnabled;
            if (shuffleEnabled) {
                const start = (currentVideoIndex >= 0 && currentVideoIndex < videoList.length) ? currentVideoIndex : 0;
                buildShuffleOrder(start);
            } else {
                shuffleOrder = [];
                shufflePos = 0;
            }
            updateShuffleButton();
            showToast(shuffleEnabled ? '🔀 Aleatorio activado' : 'Aleatorio desactivado', 'info');
        }

        function cycleSpeed() {
            const currentIdx = speeds.indexOf(playbackSpeed);
            const nextIdx = (currentIdx + 1) % speeds.length;
            playbackSpeed = speeds[nextIdx];
            v.playbackRate = playbackSpeed;
            speedBtn.textContent = playbackSpeed + 'x';
        }

        function fullscreen() {
            if (document.fullscreenElement || document.webkitFullscreenElement) {
                (document.exitFullscreen
                    ? document.exitFullscreen()
                    : document.webkitExitFullscreen());
                setIcon(fullscreenBtn, 'expand');
            } else if (typeof v.webkitEnterFullscreen === 'function') {
                // iOS Safari: requestFullscreen() no-ops on a <video playsinline>
                // element, so we must use the WebKit-prefixed native API.
                v.webkitEnterFullscreen();
                setIcon(fullscreenBtn, 'compress');
            } else {
                videoWrapper.requestFullscreen();
                setIcon(fullscreenBtn, 'compress');
            }
            // PR #3: keep body.fullscreen-active in sync so the CSS
            // scroll-lock + safe-area rules apply while in fullscreen.
            // The webkitendfullscreen listener below covers the case
            // where the user exits via the iOS native "Done" button
            // (which does NOT fire fullscreenchange).
            document.body.classList.toggle('fullscreen-active',
                !!(document.fullscreenElement || document.webkitFullscreenElement));
        }

        // PR #3: iOS Safari fires webkitendfullscreen (not fullscreenchange)
        // when the user exits via the native "Done" button. Keep the body
        // class and fullscreen icon in sync.
        v.addEventListener('webkitendfullscreen', () => {
            document.body.classList.remove('fullscreen-active');
            setIcon(fullscreenBtn, 'expand');
        });
        document.addEventListener('fullscreenchange', () => {
            const active = !!(document.fullscreenElement || document.webkitFullscreenElement);
            document.body.classList.toggle('fullscreen-active', active);
            setIcon(fullscreenBtn, active ? 'compress' : 'expand');
        });
        document.addEventListener('webkitfullscreenchange', () => {
            const active = !!(document.fullscreenElement || document.webkitFullscreenElement);
            document.body.classList.toggle('fullscreen-active', active);
            setIcon(fullscreenBtn, active ? 'compress' : 'expand');
        });

        let controlsTimeout;
        function showControls() {
            // "Gorutina" de Frontend: Monitorea actividad para ocultar UI
            videoWrapper.classList.add('show-controls');
            videoWrapper.classList.remove('hide-cursor');

            clearTimeout(controlsTimeout);
            controlsTimeout = setTimeout(() => {
                // Solo ocultamos si el video está en reproducción
                if (!v.paused) {
                    videoWrapper.classList.remove('show-controls');
                    videoWrapper.classList.add('hide-cursor');
                }
            }, 3000); // 3 segundos de gracia
        }

        videoWrapper.addEventListener('mousemove', showControls);
        videoWrapper.addEventListener('mouseenter', showControls);
        videoWrapper.addEventListener('mouseleave', () => {
            if (!v.paused) {
                videoWrapper.classList.remove('show-controls');
                videoWrapper.classList.add('hide-cursor');
            }
        });

        // Click logic (Single for play, Double for fullscreen)
        let clickTimer = null;
        videoWrapper.addEventListener('click', (e) => {
            // No activar si se hace click en controles reales
            if (e.target.closest('.player-controls') || e.target.closest('.quality-badge')) return;

            if (clickTimer === null) {
                clickTimer = setTimeout(() => {
                    toggle();
                    clickTimer = null;
                }, 300);
            } else {
                clearTimeout(clickTimer);
                clickTimer = null;
                fullscreen();
            }
        });

        // ================ EVENT LISTENERS ================
        playBtn.addEventListener('click', toggle);
        // PR #3: on portrait mobile, a single tap on the play button enters
        // fullscreen within 300ms. The 300ms delay matches the desktop
        // double-click timer (~line 1367) so a quick double-tap on the
        // videoWrapper still works on desktop. iOS Safari requires the
        // requestFullscreen() call to happen inside a user-gesture handler,
        // which a click event is.
        playBtn.addEventListener('click', () => {
            if (window.matchMedia('(orientation: portrait)').matches) {
                setTimeout(fullscreen, 300);
            }
        });
        // overlay ya no es necesario o se integra con el wrapper
        backBtn.addEventListener('click', () => v.currentTime = Math.max(0, v.currentTime - 10));
        forwardBtn.addEventListener('click', () => v.currentTime = Math.min(v.duration || 0, v.currentTime + 10));
        prevBtn.addEventListener('click', playPrev);
        nextBtn.addEventListener('click', playNext);
        speedBtn.addEventListener('click', cycleSpeed);
        fullscreenBtn.addEventListener('click', fullscreen);
        playAllBtn.addEventListener('click', playAll);
        shuffleBtn.addEventListener('click', toggleShuffle);
        pipBtn.addEventListener('click', togglePip);
        helpBtn.addEventListener('click', toggleShortcutsModal);
        shortcutsCloseBtn.addEventListener('click', () => setShortcutsModal(false));
        shortcutsModal.addEventListener('click', (e) => {
            if (e.target === shortcutsModal) setShortcutsModal(false);
        });

        volumeSlider.addEventListener('input', () => {
            v.volume = parseFloat(volumeSlider.value);
            v.muted = false;
            updateVolumeIcon();
        });

        volumeBtn.addEventListener('click', () => {
            v.muted = !v.muted;
            updateVolumeIcon();
        });

        function updateVolumeIcon() {
            if (v.muted || v.volume === 0) setIcon(volumeBtn, 'volume-xmark');
            else if (v.volume < 0.5) setIcon(volumeBtn, 'volume-low');
            else setIcon(volumeBtn, 'volume-high');
        }

        // Seek: tap en desktop, drag en mobile. Unified con pointer events.
        // pointerdown se usa en vez de mousedown/touchstart para cubrir mouse + lápiz + dedo
        // con un solo handler. Se elimina el handler de move/up al soltar.
        let seeking = false;
        function seekFromEvent(e) {
            const rect = progressBar.getBoundingClientRect();
            const clientX = e.touches ? e.touches[0].clientX : e.clientX;
            const ratio = Math.max(0, Math.min(1, (clientX - rect.left) / rect.width));
            v.currentTime = ratio * (v.duration || 0);
        }
        progressBar.addEventListener('pointerdown', (e) => {
            seeking = true;
            seekFromEvent(e);
            document.addEventListener('pointermove', onSeekMove);
            document.addEventListener('pointerup', onSeekEnd);
            e.preventDefault();
        });
        function onSeekMove(e) {
            if (!seeking) return;
            seekFromEvent(e);
        }
        function onSeekEnd() {
            seeking = false;
            document.removeEventListener('pointermove', onSeekMove);
            document.removeEventListener('pointerup', onSeekEnd);
        }
        // Fallback táctil legacy para navegadores que no soportan pointer events
        progressBar.addEventListener('touchstart', (e) => {
            if (e.pointerType) return; // ya lo cubre pointerdown
            seeking = true;
            seekFromEvent(e);
            document.addEventListener('touchmove', onSeekMoveTouch);
            document.addEventListener('touchend', onSeekEndTouch);
            e.preventDefault();
        }, { passive: false });
        function onSeekMoveTouch(e) {
            if (!seeking) return;
            seekFromEvent(e);
        }
        function onSeekEndTouch() {
            seeking = false;
            document.removeEventListener('touchmove', onSeekMoveTouch);
            document.removeEventListener('touchend', onSeekEndTouch);
        }

        // PR #2: hover preview tooltip. When the user hovers the seek bar,
        // we ask Shaka for the thumbnail matching the time at the cursor
        // position. Shaka returns {positionX, positionY, width, height} —
        // we set the tooltip's background-position to shift the sprite
        // so that one tile is visible. The CSS @media (hover: none) rule
        // hides the element entirely on touch-only devices.
        progressBar.addEventListener('mousemove', async (e) => {
            // Short-circuit when no thumbnail track is loaded or when the
            // video has no duration yet (avoids NaN division).
            if (!thumbTrackId || !v.duration) {
                previewTooltip.classList.remove('visible');
                return;
            }
            const rect = progressBar.getBoundingClientRect();
            const ratio = Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width));
            const targetTime = ratio * v.duration;

            try {
                const thumb = await shakaPlayer.getThumbnails(thumbTrackId, targetTime);
                if (!thumb) {
                    // No thumbnail covers this time (e.g. past last sample).
                    previewTooltip.classList.remove('visible');
                    return;
                }
                // Set the sprite URL once. The browser dedupes identical
                // URLs so re-setting the same value is essentially free.
                if (thumbSpriteUrl) {
                    previewTooltip.style.backgroundImage = `url(${thumbSpriteUrl})`;
                }
                // background-position is negated: the sprite is 1600x900
                // and the tile is 160x90. Setting `left: -x; top: -y`
                // reveals the correct tile in the visible 160x90 window.
                previewTooltip.style.backgroundPosition =
                    `-${thumb.positionX}px -${thumb.positionY}px`;
                // Center the tooltip on the cursor.
                previewTooltip.style.left = `${e.clientX - rect.left}px`;
                previewTooltip.classList.add('visible');
            } catch (err) {
                // Don't spam the console if Shaka temporarily fails
                // (e.g. mid-seek); just hide the tooltip.
                previewTooltip.classList.remove('visible');
            }
        });
        progressBar.addEventListener('mouseleave', () => {
            previewTooltip.classList.remove('visible');
        });

        // Video ended
        v.addEventListener('ended', () => {
            setIcon(playBtn, 'play');
            // Auto-reproducir siguiente
            if (hasNextVideo()) {
                setTimeout(() => playNext(), 1500);
            }
        });

        // ================ UI UPDATE LOOP (Reloj optimizado) ================
        setInterval(() => {
            if (v.duration && !v.paused) {
                // Progress
                progressFill.style.width = (v.currentTime / v.duration * 100) + '%';
                currentTimeEl.textContent = fmt(v.currentTime);
                durationEl.textContent = fmt(v.duration);

                // Buffer bar
                if (v.buffered.length > 0) {
                    try {
                        const buffered = v.buffered.end(v.buffered.length - 1);
                        progressBuffer.style.width = (buffered / v.duration * 100) + '%';
                        const bufferAhead = Math.max(0, buffered - v.currentTime);
                        statsBuffer.textContent = Math.round(bufferAhead) + 's';
                        nowPlayingBuffer.innerHTML = `<i class="fas fa-database"></i> Buffer: ${Math.round(bufferAhead)}s`;
                    } catch (e) { }
                }
            }
        }, 250);

        // Actualizar estadísticas de RAM menos frecuentemente (cada 2s)
        setInterval(updateRAMStats, 2000);

        async function updateRAMStats() {
            try {
                const res = await fetch('/api/stats');
                const stats = await res.json();
                document.getElementById('statsRAM').textContent = stats.cache_count;
            } catch (e) { }
        }

        // ================ SSE: TRABAJOS EN TIEMPO REAL ================
        function isPendingJob(job) {
            return !!job && (job.status === 'queued' || job.status === 'processing');
        }

        function initEventSource() {
            if (eventSource || typeof EventSource === 'undefined') return;
            eventSource = new EventSource('/api/events');
            eventSource.addEventListener('jobs', onJobsEvent);
            eventSource.addEventListener('error', () => {
                if (!eventSource) return;
                if (eventSource.readyState === EventSource.CLOSED) {
                    eventSource.close();
                    eventSource = null;
                    clearTimeout(sseRetryTimer);
                    sseRetryTimer = setTimeout(initEventSource, 5000);
                }
            });
        }

        function closeEventSource() {
            clearTimeout(sseRetryTimer);
            sseRetryTimer = null;
            if (eventSource) {
                eventSource.close();
                eventSource = null;
            }
        }

        function onJobsEvent(event) {
            let jobs;
            try {
                jobs = JSON.parse(event.data);
            } catch (err) {
                console.error('SSE: snapshot de trabajos inválido', err);
                return;
            }
            if (Array.isArray(jobs)) {
                handleJobsSnapshot(jobs);
            }
        }

        function handleJobsSnapshot(jobs) {
            const nextStatuses = new Map();
            const completedJobs = [];
            const failedJobs = [];

            jobs.forEach(job => {
                if (!job || typeof job !== 'object') return;
                const id = job.id || `${job.video_name || 'job'}:${job.created_at || ''}`;
                const status = job.status || '';
                nextStatuses.set(id, status);
                if (!hasJobSnapshot) return;
                const previous = jobStatuses.get(id);
                if (status === 'completed' && previous !== 'completed') {
                    completedJobs.push(job);
                } else if (status === 'failed' && previous !== 'failed') {
                    failedJobs.push(job);
                }
            });

            const pendingJobs = jobs.filter(isPendingJob);
            updateJobsUi(pendingJobs);

            if (!hasJobSnapshot) {
                // Primera foto: establece la línea base sin disparar toasts.
                jobStatuses = nextStatuses;
                previousPendingJobs = pendingJobs.length;
                hasJobSnapshot = true;
                return;
            }

            completedJobs.forEach(job => {
                showToast(`✅ ${job.video_name || 'Video'} procesado exitosamente`, 'success');
            });
            failedJobs.forEach(job => {
                showToast(`❌ Error procesando ${job.video_name || 'Video'}`, 'error');
            });

            if (completedJobs.length > 0) {
                loadPlaylist();
            }

            if (processAllActive && pendingJobs.length === 0) {
                const announce = previousPendingJobs > 0 && completedJobs.length > 0;
                processAllActive = false;
                if (announce) {
                    showToast('✅ Todos los videos han sido procesados', 'success');
                }
            }

            jobStatuses = nextStatuses;
            previousPendingJobs = pendingJobs.length;
        }

        function updateJobsUi(pendingJobs) {
            if (pendingJobs.length > 0) {
                const activeJob = pendingJobs.find(job => job.status === 'processing');
                const progress = activeJob && typeof activeJob.progress === 'number'
                    ? ` (${activeJob.progress}%)`
                    : '';
                processAllBtn.classList.add('processing');
                processAllBtn.setAttribute('aria-busy', 'true');
                processAllBtn.title = activeJob
                    ? `Procesando: ${activeJob.video_name || 'video'}${progress} · ${pendingJobs.length} en cola`
                    : `${pendingJobs.length} video(s) en cola`;
            } else {
                processAllBtn.classList.remove('processing');
                processAllBtn.setAttribute('aria-busy', 'false');
                processAllBtn.title = 'Procesar todos los videos';
            }
        }

        window.addEventListener('pagehide', closeEventSource);
        window.addEventListener('pageshow', (event) => {
            if (event.persisted) initEventSource();
        });

        // ================ SHAKA EVENTS ================
        function onAdaptation() {
            if (!shakaPlayer) return;
            const tracks = shakaPlayer.getVariantTracks();
            const active = tracks.find(t => t.active);
            if (active) {
                const quality = active.height + 'p';
                const bitrate = (active.bandwidth / 1000).toFixed(0);

                qualityBadge.innerHTML = `<i class="fas fa-signal"></i> ${quality}`;
                nowPlayingQuality.innerHTML = `<i class="fas fa-signal"></i> ${quality}`;
                nowPlayingBitrate.innerHTML = `<i class="fas fa-gauge-high"></i> ${bitrate} kbps`;

                statsQuality.textContent = quality;
                statsBitrate.textContent = bitrate + 'k';
            }
        }

        function onBuffering(event) {
            bufferingIndicator.classList.toggle('active', event.buffering);
        }

        function onShakaError(event) {
            console.error('Shaka Error:', event.detail);
            showToast('Error de reproducción: ' + event.detail.code, 'error');
        }

        // ================ UPLOAD ================
        uploadBtn.addEventListener('click', () => fileInput.click());
        uploadZone.addEventListener('click', () => fileInput.click());

        // Drag & drop
        uploadZone.addEventListener('dragover', e => {
            e.preventDefault();
            uploadZone.classList.add('dragover');
        });
        uploadZone.addEventListener('dragleave', () => uploadZone.classList.remove('dragover'));
        uploadZone.addEventListener('drop', e => {
            e.preventDefault();
            uploadZone.classList.remove('dragover');
            if (e.dataTransfer.files.length) {
                uploadFile(e.dataTransfer.files[0]);
            }
        });

        fileInput.addEventListener('change', e => {
            if (e.target.files.length) {
                uploadFile(e.target.files[0]);
            }
        });

        async function uploadFile(file) {
            const formData = new FormData();
            formData.append('video', file);
            formData.append('auto_process', 'true');

            showToast(`Subiendo: ${file.name}...`, 'info');

            try {
                const response = await fetch('/api/upload', {
                    method: 'POST',
                    body: formData,
                });
                const result = await response.json();
                if (result.error) {
                    showToast(result.error, 'error');
                } else {
                    showToast(`✅ ${file.name} subido y encolado para procesamiento`, 'success');
                    setTimeout(loadPlaylist, 1000);
                }
            } catch (e) {
                showToast('Error al subir el archivo', 'error');
            }
        }

        // ================ PROCESS ================
        async function processVideo(fileName) {
            showToast(`Procesando: ${fileName}...`, 'info');
            try {
                const response = await fetch('/api/process', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ file_name: fileName }),
                });
                const result = await response.json();
                if (result.error) {
                    showToast(result.error, 'error');
                } else {
                    showToast(`📋 ${fileName} encolado para transcodificación DASH`, 'success');
                }
            } catch (e) {
                showToast('Error al procesar video', 'error');
            }
        }

        async function deleteVideo(fileName, index) {
            if (!confirm(`¿Eliminar "${fileName}" permanentemente?`)) return;
            showToast(`Eliminando: ${fileName}...`, 'info');
            try {
                const response = await fetch('/api/delete', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ file_name: fileName }),
                });
                const result = await response.json();
                if (result.error) {
                    showToast(result.error, 'error');
                    return;
                }
                // Resolver el índice contra el estado actual: el índice capturado
                // en el closure quedó obsoleto tras borrados anteriores.
                let currentIndex = videoList.findIndex(video => video.file_name === fileName);
                if (currentIndex === -1) currentIndex = index;
                if (currentIndex < 0 || currentIndex >= videoList.length) {
                    await loadPlaylist();
                    return;
                }

                const deletingCurrent = currentIndex === currentVideoIndex;
                videoList.splice(currentIndex, 1);
                shuffleOrder = [];
                shufflePos = 0;

                if (deletingCurrent) {
                    stop();
                    try { shakaPlayer.unload(); } catch (_) {}
                    nowPlayingTitle.textContent = 'Ninguno';
                    currentVideoIndex = -1;
                } else if (currentIndex < currentVideoIndex) {
                    currentVideoIndex--;
                }

                // Reconstruir la lista para que cada ítem reciba índices nuevos.
                renderPlaylist();
                showToast(`🗑️ ${result.message}`, 'success');
            } catch (e) {
                showToast('Error al eliminar video', 'error');
            }
        }

        processAllBtn.addEventListener('click', async () => {
            try {
                const response = await fetch('/api/process/all', { method: 'POST' });
                const result = await response.json();
                if (result.error) {
                    showToast(result.error, 'error');
                    return;
                }
                showToast(`🚀 ${result.count} videos encolados para procesamiento`, 'info');
                if (result.count > 0) {
                    processAllActive = true;
                }
            } catch (e) {
                showToast('Error al procesar videos', 'error');
            }
        });

        // Refresh
        refreshBtn.addEventListener('click', () => {
            loadPlaylist();
            showToast('Biblioteca actualizada', 'info');
        });

        // ================ PICTURE-IN-PICTURE ================
        function updatePipButton() {
            const active = document.pictureInPictureElement === v;
            pipBtn.classList.toggle('active', active);
            pipBtn.setAttribute('aria-pressed', active ? 'true' : 'false');
            pipBtn.title = active ? 'Salir de Picture-in-Picture (I)' : 'Picture-in-Picture (I)';
        }

        function initPip() {
            if (!pipSupported) {
                pipBtn.hidden = true;
                pipBtn.disabled = true;
                return;
            }
            pipBtn.hidden = false;
            pipBtn.disabled = false;
            v.addEventListener('enterpictureinpicture', updatePipButton);
            v.addEventListener('leavepictureinpicture', updatePipButton);
            updatePipButton();
        }

        async function togglePip() {
            if (!pipSupported) {
                showToast('Picture-in-Picture no está disponible en este navegador', 'info');
                return;
            }
            try {
                if (document.pictureInPictureElement === v) {
                    await document.exitPictureInPicture();
                } else {
                    await v.requestPictureInPicture();
                }
            } catch (err) {
                console.error('Error de Picture-in-Picture:', err);
                showToast('No se pudo activar Picture-in-Picture', 'error');
            }
            updatePipButton();
        }

        // ================ AYUDA DE ATAJOS ================
        function isShortcutsModalOpen() {
            return !!(shortcutsModal && !shortcutsModal.hidden);
        }

        function setShortcutsModal(open) {
            if (!shortcutsModal) return;
            if (open) {
                shortcutsModal.hidden = false;
                const dialog = shortcutsModal.querySelector('.shortcuts-dialog');
                if (dialog) dialog.focus();
            } else {
                const active = document.activeElement;
                if (active && shortcutsModal.contains(active)) active.blur();
                shortcutsModal.hidden = true;
            }
        }

        function toggleShortcutsModal() {
            setShortcutsModal(!isShortcutsModalOpen());
        }

        // ================ KEYBOARD SHORTCUTS ================
        document.addEventListener('keydown', e => {
            const target = e.target;
            const tagName = target && target.tagName ? target.tagName.toUpperCase() : '';
            if (tagName === 'INPUT' || tagName === 'TEXTAREA' || tagName === 'SELECT' || (target && target.isContentEditable)) {
                return;
            }
            if (e.ctrlKey || e.metaKey || e.altKey) return;

            if (isShortcutsModalOpen()) {
                if (e.key === 'Escape' || e.code === 'Escape') {
                    e.preventDefault();
                    setShortcutsModal(false);
                } else if (e.key === '?') {
                    e.preventDefault();
                    setShortcutsModal(false);
                } else if (e.code === 'Space' || e.code === 'Enter') {
                    e.preventDefault();
                }
                return;
            }

            if (e.key === '?') {
                e.preventDefault();
                setShortcutsModal(true);
                return;
            }

            switch (e.code) {
                case 'Space': e.preventDefault(); toggle(); break;
                case 'ArrowLeft': v.currentTime = Math.max(0, v.currentTime - 10); break;
                case 'ArrowRight': v.currentTime = Math.min(v.duration || 0, v.currentTime + 10); break;
                case 'KeyM': v.muted = !v.muted; updateVolumeIcon(); break;
                case 'KeyF': fullscreen(); break;
                case 'KeyN': playNext(); break;
                case 'KeyP': playPrev(); break;
                case 'KeyI': togglePip(); break;
            }
        });

        // ================ UTILITIES ================
        function formatFileSize(bytes) {
            if (!bytes) return '';
            if (bytes >= 1073741824) return (bytes / 1073741824).toFixed(1) + ' GB';
            if (bytes >= 1048576) return (bytes / 1048576).toFixed(1) + ' MB';
            return (bytes / 1024).toFixed(0) + ' KB';
        }

        function showToast(message, type = 'info') {
            const container = document.getElementById('toastContainer');
            const toast = document.createElement('div');
            toast.className = `toast ${type}`;

            const icons = { success: 'check-circle', error: 'circle-exclamation', info: 'circle-info' };
            const icon = document.createElement('i');
            icon.className = `fas fa-${icons[type] || icons.info}`;
            const text = document.createElement('span');
            text.textContent = message;
            toast.appendChild(icon);
            toast.appendChild(text);
            container.appendChild(toast);

            setTimeout(() => {
                toast.style.opacity = '0';
                toast.style.transform = 'translateX(100%)';
                toast.style.transition = '0.3s ease';
                setTimeout(() => toast.remove(), 300);
            }, 4000);
        }

        // ================ INIT ================
        document.addEventListener('DOMContentLoaded', () => {
            initPip();
            updateShuffleButton();
            initApp();
            showControls();
        });
        // ================ QUALITY SELECTION ================
        qualityBtn.addEventListener('click', (e) => {
            e.stopPropagation();
            updateQualityMenu();
            qualityMenu.classList.toggle('show');
        });

        document.addEventListener('click', () => {
            qualityMenu.classList.remove('show');
        });

        function createQualityMenuItem(label, active, trackId) {
            const item = document.createElement('div');
            item.className = `quality-item${active ? ' active' : ''}`;
            item.setAttribute('role', 'button');
            item.tabIndex = 0;
            item.dataset.trackId = String(trackId);

            const text = document.createElement('span');
            text.textContent = label;
            const check = document.createElement('i');
            check.className = 'fas fa-check';
            item.appendChild(text);
            item.appendChild(check);

            item.addEventListener('click', (e) => {
                e.stopPropagation();
                setQuality(trackId);
            });
            item.addEventListener('keydown', (e) => {
                if (e.key === 'Enter' || e.code === 'Space') {
                    e.preventDefault();
                    e.stopPropagation();
                    setQuality(trackId);
                }
            });
            return item;
        }

        function updateQualityMenu() {
            if (!shakaPlayer) return;

            const tracks = shakaPlayer.getVariantTracks();
            const config = shakaPlayer.getConfiguration();
            const isAuto = config.abr.enabled;

            // Ordenar por altura desc
            tracks.sort((a, b) => b.height - a.height);

            qualityMenu.innerHTML = '';
            qualityMenu.appendChild(createQualityMenuItem('Auto (Inteligente)', isAuto, 'auto'));

            const separator = document.createElement('div');
            separator.style.cssText = 'height: 1px; background: var(--border); margin: 4px 0;';
            qualityMenu.appendChild(separator);

            // Filtrar duplicados de altura (a veces Shaka da varios tracks por resolución)
            const seenHeights = new Set();
            tracks.forEach(track => {
                if (track.height && !seenHeights.has(track.height)) {
                    const isActive = !isAuto && track.active;
                    qualityMenu.appendChild(createQualityMenuItem(`${track.height}p`, isActive, track.id));
                    seenHeights.add(track.height);
                }
            });
        }

        function setQuality(trackId) {
            if (!shakaPlayer) return;
            if (trackId === 'auto') {
                shakaPlayer.configure({ abr: { enabled: true } });
                qualityBadge.innerHTML = '<i class="fas fa-signal"></i> Auto';
                showToast('Calidad: Automática', 'success');
            } else {
                shakaPlayer.configure({ abr: { enabled: false } });
                const tracks = shakaPlayer.getVariantTracks();
                const track = tracks.find(t => t.id === trackId);
                if (track) {
                    shakaPlayer.selectVariantTrack(track, true);
                    qualityBadge.innerHTML = `<i class="fas fa-signal"></i> ${track.height}p`;
                    showToast(`Calidad fijada: ${track.height}p`, 'info');
                }
            }
            onAdaptation(); // Actualizar UI inmediatamente
            qualityMenu.classList.remove('show');
        }

        // Cerrar al ocultarse el mouse
        let menuTimeout;
        qualityMenu.addEventListener('mouseenter', () => clearTimeout(menuTimeout));

        // ================ PWA / SERVICE WORKER ================
        // El SW no puede precachear el shell (sus fetch no llevan Basic Auth);
        // la página sí, así que calentamos la cache del shell desde acá.
        // Mantener en sincronía con PRECACHE_URLS de sw.js.
        const SHELL_CACHE_NAME = 'streamdavefast-shell-v1';
        const SHELL_PRECACHE_URLS = [
            '/',
            '/index.html',
            '/assets/app.css',
            '/assets/app.js',
            '/assets/shaka-player.compiled.js',
            '/assets/fontawesome/css/all.min.css',
            '/assets/fontawesome/webfonts/fa-brands-400.woff2',
            '/assets/fontawesome/webfonts/fa-regular-400.woff2',
            '/assets/fontawesome/webfonts/fa-solid-900.woff2',
            '/assets/fontawesome/webfonts/fa-v4compatibility.woff2',
            '/assets/fonts/inter-latin-300-normal.woff2',
            '/assets/fonts/inter-latin-400-normal.woff2',
            '/assets/fonts/inter-latin-500-normal.woff2',
            '/assets/fonts/inter-latin-600-normal.woff2',
            '/assets/fonts/inter-latin-700-normal.woff2',
            '/manifest.webmanifest',
            '/assets/icons/icon-192.png',
            '/assets/icons/icon-512.png',
        ];
        async function warmShellCache() {
            if (!('caches' in window)) return;
            try {
                const cache = await caches.open(SHELL_CACHE_NAME);
                await Promise.all(SHELL_PRECACHE_URLS.map(async (url) => {
                    if (await cache.match(url)) return;
                    try {
                        const response = await fetch(url);
                        if (response.ok) await cache.put(url, response.clone());
                    } catch (err) {
                        // Sin red: se reintenta en la próxima carga.
                    }
                }));
            } catch (err) {
                console.warn('No se pudo precachear el shell:', err);
            }
        }
        if ('serviceWorker' in navigator) {
            window.addEventListener('load', () => {
                navigator.serviceWorker.register('/sw.js')
                    .then(() => warmShellCache())
                    .catch((err) => {
                        console.warn('No se pudo registrar el service worker:', err);
                    });
            });
        }
