// Station player. Uses no cookies, no storage and no third-party files.
(() => {
  const text = /^tr\b/i.test(document.documentElement.lang || navigator.language)
    ? { play: 'Oynat', stop: 'Durdur', volume: 'Ses düzeyi', off: 'Yayın şu anda kapalı' }
    : { play: 'Play', stop: 'Stop', volume: 'Volume', off: 'Off air at the moment' };
  const root = document.getElementById('player');
  const button = document.getElementById('toggle');
  const titleEl = document.getElementById('title');
  const volume = document.getElementById('volume');
  const { station, stream, hls: hasHLS, servers } = root.dataset;
  const ios = /iP(hone|ad|od)/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
  // Not every browser can play an Ogg or FLAC stream; HLS then has it as AAC.
  const direct = !root.dataset.type || new Audio().canPlayType(root.dataset.type) !== '';
  const ways = hasHLS === 'true' ? (ios || !direct ? ['hls', 'icecast'] : ['icecast', 'hls']) : ['icecast'];

  // With several servers hls.js should change to the next one while the old
  // audio is still playing, instead of waiting for a server that is gone.
  const impatient = { default: {
    maxTimeToFirstByteMs: 2500, maxLoadTimeMs: 20000, timeoutRetry: null,
    errorRetry: { maxNumRetry: 1, retryDelayMs: 300, maxRetryDelayMs: 300 },
  } };

  let audio = null, hls = null, wanted = false, way = 0, failures = 0, timer = 0, watchdog = 0;

  document.documentElement.lang = text.play === 'Play' ? 'en' : 'tr';
  volume.setAttribute('aria-label', text.volume);
  const status = (s) => { titleEl.textContent = s || '\u00a0'; };
  const show = () => {
    root.classList.toggle('on', wanted);
    root.classList.toggle('wait', wanted && !(audio && !audio.paused && audio.currentTime > 0));
    button.setAttribute('aria-pressed', String(wanted));
    button.setAttribute('aria-label', wanted ? text.stop : text.play);
  };

  async function onAir() {
    try {
      const r = await fetch(`/${station}/nowplaying.json`, { cache: 'no-store', signal: AbortSignal.timeout(4000) });
      return (await r.json()).playing;
    } catch { return false; }
  }

  function teardown() {
    clearTimeout(timer);
    clearTimeout(watchdog);
    if (hls) { hls.destroy(); hls = null; }
    if (audio) { const a = audio; audio = null; a.pause(); a.removeAttribute('src'); a.load(); }
  }

  function loadHlsLibrary() {
    return window.Hls ? Promise.resolve() : new Promise((ok, fail) => {
      const s = document.createElement('script');
      s.src = '/player-assets/hls.js';
      s.onload = ok; s.onerror = fail;
      document.head.append(s);
    });
  }

  function failed(a) {
    if (!wanted || a !== audio) return;
    failures++;
    way = (way + 1) % ways.length;
    teardown();
    // Try the other way at once, then slow down.
    timer = setTimeout(start, failures < ways.length ? 0 : Math.min(2000 * failures, 15000));
    show();
  }

  async function start() {
    const a = audio = new Audio();
    root.dataset.way = ways[way];
    a.volume = volume.value / 100;
    a.addEventListener('playing', () => { failures = 0; clearTimeout(watchdog); show(); });
    a.addEventListener('waiting', () => {
      clearTimeout(watchdog);
      const since = Date.now();
      // If the stream is on air but nothing arrives, the way to the server is
      // broken. Otherwise wait longer than the server does for a lost source.
      const check = async () => {
        const broken = Date.now() - since > 40000 || await onAir();
        if (a !== audio || a.readyState >= 3) return; // it came back meanwhile
        if (broken) return failed(a);
        watchdog = setTimeout(check, 3000);
      };
      watchdog = setTimeout(check, 5000);
      show();
    });
    // After a lost sound device hls.js loads the audio again but leaves it paused.
    a.addEventListener('canplay', () => { if (wanted && a === audio && a.paused) a.play().catch(() => {}); });
    a.addEventListener('timeupdate', () => { clearTimeout(watchdog); show(); }, { once: true });
    a.addEventListener('ended', () => failed(a));
    if (ways[way] === 'icecast') {
      a.addEventListener('error', () => failed(a));
      a.src = `${stream}?t=${Date.now()}`;
    } else if (a.canPlayType('application/vnd.apple.mpegurl') && (ios || !window.MediaSource)) {
      a.addEventListener('error', () => failed(a));
      a.src = `${stream}/hls.m3u8`;
    } else {
      try { await loadHlsLibrary(); } catch { return failed(a); }
      if (a !== audio) return;
      if (!Hls.isSupported()) return failed(a);
      hls = new Hls(servers ? { fragLoadPolicy: impatient, playlistLoadPolicy: impatient } : {});
      hls.on(Hls.Events.ERROR, (_, e) => { if (e.fatal) failed(a); });
      hls.loadSource(`${stream}/hls.m3u8`);
      hls.attachMedia(a);
    }
    a.play().catch((e) => {
      if (a !== audio) return;
      if (e.name === 'NotAllowedError') { wanted = false; teardown(); show(); } else if (e.name !== 'AbortError') failed(a);
    });
  }

  function set(on) {
    wanted = on;
    failures = 0; way = 0;
    teardown();
    if (on) start();
    show();
  }
  button.addEventListener('click', () => set(!wanted));
  if ('mediaSession' in navigator) { // lock screen, headphones, media keys
    navigator.mediaSession.setActionHandler('play', () => set(true)); // live again, not where it was paused
    navigator.mediaSession.setActionHandler('pause', () => {
      wanted = false;
      clearTimeout(timer);
      clearTimeout(watchdog);
      if (hls) hls.stopLoad();
      if (audio) audio.pause(); // kept, so that the lock screen still shows the player
      show();
    });
  }
  volume.addEventListener('input', () => { if (audio) audio.volume = volume.value / 100; });

  async function refresh() {
    try {
      const r = await fetch(`/${station}/nowplaying.json`);
      const d = await r.json();
      if (!root.dataset.name) status(d.online ? d.title : text.off); // the large page shows it in page.js
      document.dispatchEvent(new CustomEvent('nowplaying', { detail: d }));
      if (d.title && 'mediaSession' in navigator) navigator.mediaSession.metadata = new MediaMetadata({ title: d.title, artist: d.name, artwork: d.cover ? [{ src: d.cover }] : [] });
    } catch { /* the next round tries again */ }
  }
  refresh();
  setInterval(() => { if (!document.hidden || wanted) refresh(); }, 10000);
  show();
})();
