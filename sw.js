// StreamDaveFast — Service Worker (solo shell; API y multimedia siempre por red)
// El precache del shell se hace desde la página (assets/app.js) porque los
// fetch() iniciados por el SW no llevan las credenciales Basic Auth de la app.
// Aquí solo se cachea en runtime lo que la página ya pidió autenticado.
const CACHE_NAME = 'streamdavefast-shell-v1';

self.addEventListener('install', () => {
    // Sin precache por red: el shell está protegido por Basic Auth y un
    // fetch() desde el SW no envía credenciales.
    self.skipWaiting();
});

self.addEventListener('activate', (event) => {
    event.waitUntil(
        caches.keys()
            .then((keys) => Promise.all(
                keys
                    .filter((key) => key !== CACHE_NAME)
                    .map((key) => caches.delete(key))
            ))
            .then(() => self.clients.claim())
    );
});

self.addEventListener('fetch', (event) => {
    const request = event.request;
    if (request.method !== 'GET') return;

    let url;
    try {
        url = new URL(request.url);
    } catch (err) {
        return;
    }

    if (url.origin !== self.location.origin) return;

    // API y contenido multimedia (videos/segmentos) siempre por red, nunca en caché.
    if (
        url.pathname.startsWith('/api/') ||
        url.pathname === '/api' ||
        url.pathname.startsWith('/processed/') ||
        url.pathname.startsWith('/Videos/')
    ) {
        return;
    }

    // El script del SW nunca se cachea: el navegador debe revalidarlo siempre.
    if (url.pathname === '/sw.js') return;

    // Navegación: red primero y fallback al index cacheado cuando no hay conexión.
    if (request.mode === 'navigate') {
        event.respondWith(
            fetch(request).catch(() =>
                caches.match('/index.html').then((cached) => cached || caches.match('/'))
            )
        );
        return;
    }

    // Shell: cache-first; en miss va a la red y guarda la copia autenticada.
    event.respondWith(
        caches.match(request).then((cached) => {
            if (cached) return cached;
            return fetch(request).then((response) => {
                if (response && response.ok && response.type === 'basic') {
                    const copy = response.clone();
                    caches.open(CACHE_NAME)
                        .then((cache) => cache.put(request, copy))
                        .catch(() => {});
                }
                return response;
            });
        })
    );
});
