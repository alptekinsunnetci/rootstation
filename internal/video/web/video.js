// Video player. Uses no cookies, no storage and no third-party files.
(() => {
  const root = document.getElementById('video');
  const video = root.querySelector('video');
  const el = (id) => root.querySelector('#' + id);
  const { station, low, source } = root.dataset; // source: address of a recording
  const seek = el('seek');
  const say = root.dataset;
  const phone = /iP(hone|od)/.test(navigator.userAgent);
  const native = video.canPlayType('application/vnd.apple.mpegurl') && (phone || !(window.MediaSource || window.ManagedMediaSource));

  let at = 0; // where a recording goes on
  let before = ''; // the session before this one; the server knows whether the station has ended it
  let stopped = 0; // when the viewer pressed pause
  let hls = null, online = Boolean(source), wanted = !source && !/[?&]autoplay=0\b/.test(location.search), failures = 0, timer = 0, session = '', started = false;
  let rtc = null, instant = false, paused = false, notBefore = 0; // WebRTC: whether the station offers it, whether its encoder is away, and when to try it again
  let remote = '', heard = 0, asking = false, avoid = ''; // the edge server that sends the stream, and when it last did

  const loaded = () => hls || rtc || video.src;
  const flag = (name, on) => root.classList.toggle(name, on);
  function show() {
    flag('off', !started || !online);
    flag('ready', online && !started && !wanted && (!source || !at)); // waits for a click
    flag('playing', !video.paused);
    flag('paused', video.paused && !wanted);
    flag('muted', video.muted || video.volume === 0);
    flag('silent', video.muted);
    flag('whole', document.fullscreenElement === root);
    el('play').setAttribute('aria-label', video.paused ? say.play : say.pause);
    el('mute').setAttribute('aria-label', video.muted ? say.unmute : say.mute);
    el('full').setAttribute('aria-label', document.fullscreenElement === root ? say.fullEnd : say.full);
  }
  function notice(message, hint = '') {
    el('message').textContent = message;
    el('hint').textContent = hint;
  }

  // Tells the server that this viewer is gone, so that the number is right at once.
  function goodbye() {
    if (session) navigator.sendBeacon(`/${station}/hls/${session}/leave`);
    session = '';
  }
  function teardown() {
    clearTimeout(timer);
    if (hls) { hls.destroy(); hls = null; }
    if (rtc) { rtc.close(); rtc = null; video.srcObject = null; }
    if (session) before = session;
    goodbye();
    if (video.src) { video.removeAttribute('src'); video.load(); }
    started = false; remote = '';
    flag('edge', false);
    el('quality').hidden = true;
  }

  let loading = null;
  const library = () => window.Hls ? Promise.resolve() : loading ??= new Promise((ok, fail) => {
    const s = document.createElement('script');
    s.src = '/player-assets/hls.js';
    s.onload = ok; s.onerror = () => { loading = null; fail(); };
    document.head.append(s);
  });
  function sentAway() {
    teardown();
    online = false; wanted = false;
    clearTimeout(timer);
    notice(say.blocked);
    show();
  }

  function again(message) {
    teardown();
    failures++;
    if (source && failures > 5) { online = false; notice(say.gone, say.goneHint); return show(); }
    notice(message);
    timer = setTimeout(check, Math.min(1500 * failures, 12000));
    show();
  }

  function play() {
    video.play().catch((e) => {
      if (e.name === 'NotAllowedError' && !video.muted) { video.muted = true; return play(); }
      if (e.name === 'NotAllowedError') { wanted = false; show(); }
    });
  }

  // WebRTC (WHEP) is tried first. Whatever goes wrong, HLS takes over.
  async function direct() {
    const pc = rtc = new RTCPeerConnection();
    const other = (wait) => { // HLS instead
      if (pc !== rtc) return;
      notBefore = Date.now() + wait;
      teardown();
      start();
      show();
    };
    root.dataset.way = 'webrtc';
    const stream = new MediaStream();
    pc.ontrack = (e) => stream.addTrack(e.track);
    pc.addTransceiver('video', { direction: 'recvonly' });
    pc.addTransceiver('audio', { direction: 'recvonly' });
    try {
      const sdp = (await pc.createOffer()).sdp.replace(/useinbandfec=1/g, 'useinbandfec=1;stereo=1'); // without addresses of the viewer
      await pc.setLocalDescription({ type: 'offer', sdp });
      const r = await fetch(`/${station}/whep`, { method: 'POST', headers: { 'Content-Type': 'application/sdp', 'Last-Session': before }, body: sdp, signal: AbortSignal.timeout(5000) });
      const sid = r.ok && r.headers.get('Location')?.split('/').pop();
      if (pc !== rtc) { if (sid) navigator.sendBeacon(`/${station}/hls/${sid}/leave`); return; }
      if (r.status === 403) return sentAway();
      if (!sid) return other(60000);
      session = sid;
      await pc.setRemoteDescription({ type: 'answer', sdp: await r.text() });
    } catch { return other(60000); }
    if (pc !== rtc) return;
    video.srcObject = stream;
    play();
    // No connection at first means that UDP does not get through. Later the
    // picture may stand still because the encoder pauses: then nothing comes.
    const begun = Date.now();
    let frames = 0, bytes = 0, moved = begun, poor = 0;
    const watch = setInterval(async () => {
      if (pc !== rtc) return clearInterval(watch);
      let s = null;
      (await pc.getStats()).forEach((x) => { if (x.type === 'inbound-rtp' && x.kind === 'video') s = x; });
      if (pc !== rtc) return;
      const now = Date.now(), decoded = s?.framesDecoded ?? 0, received = s?.bytesReceived ?? 0;
      const ended = pc.getReceivers()[0]?.transport?.state === 'closed'; // by the server
      const gone = ended || ['disconnected', 'failed', 'closed'].includes(pc.connectionState);
      if (decoded > frames) { moved = now; poor = Math.max(0, poor - 0.25); }
      else if (frames && received > bytes && !document.hidden) poor++;
      if (frames && now - moved > 1000) flag('wait', true);
      [frames, bytes] = [decoded, received];
      if (!frames) {
        if (pc.connectionState !== 'connected') { if (now - begun > 6000) other(Infinity); }
        else if (now - begun > 15000) other(60000); // it begins with a key frame, which may take a while
      }
      else if (poor > 8) other(Infinity); // the line is too slow for this
      else if (gone && now - moved > 1500 || !paused && now - moved > 10000) {
        if (!ended && now - begun < 30000) notBefore = now + 60000;
        teardown();
        check();
      }
    }, 500);
  }

  async function start() {
    const url = source || `/${station}/live.m3u8`;
    flag('wait', true);
    if (instant && !source && Date.now() >= notBefore) return direct();
    if (native) {
      root.dataset.way = 'native';
      video.src = url;
      play();
      return;
    }
    try { await library(); } catch { return loaded() || again(say.problem); }
    if (loaded() || !wanted || !online) return; // much can happen meanwhile
    if (!window.Hls || !Hls.isSupported()) { video.src = url; return play(); }
    root.dataset.way = 'hls.js';
    const h = hls = new Hls({ capLevelToPlayerSize: true, backBufferLength: 60, ...(source ? { startPosition: at } : { lowLatencyMode: true, maxLiveSyncPlaybackRate: 1.1 }) });
    h.on(Hls.Events.MANIFEST_PARSED, () => { qualities(); play(); });
    h.on(Hls.Events.LEVEL_SWITCHED, qualities);
    h.on(Hls.Events.LEVEL_LOADING, (_, d) => {
      session = d.url.match(/\/hls\/([^/]+)\//)?.[1] ?? session;
      const from = new URL(d.url, location.href).origin;
      remote = from === location.origin ? '' : from;
    });
    heard = Date.now();
    for (const e of [Hls.Events.LEVEL_LOADED, Hls.Events.FRAG_LOADED]) h.on(e, () => { heard = Date.now(); });
    let recovered = 0;
    h.on(Hls.Events.ERROR, (_, e) => {
      if (!e.fatal || h !== hls) return;
      const code = e.response?.code;
      if (code === 403) return sentAway();
      if (e.type === Hls.ErrorTypes.MEDIA_ERROR && Date.now() - recovered > 10000) { recovered = Date.now(); return h.recoverMediaError(); }
      again(code === 503 ? say.busy : say.problem);
    });
    const query = source ? '' : [low === 'true' && 'low=1', avoid && 'avoid=' + encodeURIComponent(avoid)].filter(Boolean).join('&');
    avoid = '';
    h.loadSource(query ? url + '?' + query : url);
    h.attachMedia(video);
  }

  // An edge server that is gone or hangs is left at once. An encoder that is
  // gone looks the same at first, therefore the edge is asked.
  setInterval(async () => {
    if (!hls || !remote || asking || Date.now() - heard < 2500) return;
    const h = hls, from = remote;
    asking = true;
    try { await fetch(`${from}/${station}/alive`, { cache: 'no-store', signal: AbortSignal.timeout(2000) }); } catch {
      if (h === hls) { teardown(); avoid = from; notice(say.problem); show(); start(); }
    }
    asking = false;
  }, 500);

  // The choice only appears when the station offers several qualities.
  function qualities() {
    const box = el('quality'), select = box.firstElementChild.nextElementSibling;
    box.hidden = !hls || hls.levels.length < 2;
    if (box.hidden) return;
    const now = hls.autoLevelEnabled ? -1 : hls.currentLevel;
    const height = hls.levels[hls.currentLevel]?.height;
    const option = (v, text) => new Option(text, v, false, v === now);
    select.replaceChildren(option(-1, hls.autoLevelEnabled && height ? `${say.auto} (${height}p)` : say.auto),
      ...hls.levels.map((l, i) => [l.height, i]).sort((a, b) => b[0] - a[0]).map(([h, i]) => option(i, `${h}p`)));
    select.onchange = () => { hls.nextLevel = Number(select.value); };
  }

  async function check() {
    clearTimeout(timer);
    if (source) { if (wanted && !loaded()) start(); return show(); }
    let d = null;
    try {
      const r = await fetch(`/${station}/status.json`, { cache: 'no-store', signal: AbortSignal.timeout(5000) });
      if (r.ok) d = await r.json();
    } catch { /* the next round tries again */ }
    if (d) {
      document.dispatchEvent(new CustomEvent('station', { detail: d }));
      const was = online;
      instant = Boolean(d.webrtc && window.RTCPeerConnection);
      paused = d.state === 'hold';
      online = d.online || instant && Date.now() >= notBefore; // WebRTC is ready before HLS
      if (online && !was) failures = 0;
      if (!online && (!started || rtc || video.paused || video.readyState < 3)) {
        if (loaded()) teardown();
        notice(say.off, say.offHint);
      }
    }
    if (online && wanted && !loaded()) start();
    if (rtc && !wanted && video.paused && Date.now() - stopped > 60000) teardown(); // it would go on receiving
    show();
    timer = setTimeout(check, document.hidden && !wanted ? 30000 : 5000);
  }

  const latency = () => hls?.latency ?? 0;
  function follow() {
    if (rtc || !hls || video.paused) return flag('edge', !video.paused && started);
    flag('edge', latency() < (hls.targetLatency ?? 6) + 4);
  }
  function toLive() {
    if (rtc) return;
    if (hls?.liveSyncPosition) video.currentTime = hls.liveSyncPosition;
    else if (video.seekable.length) video.currentTime = video.seekable.end(video.seekable.length - 1) - 3;
  }
  function toggle() {
    wanted = video.paused;
    if (!wanted) { stopped = Date.now(); video.pause(); return show(); }
    if (!started) video.muted = false; // after a click browsers allow sound
    if (!started && !loaded()) return check();
    if (!source) toLive(); // live again, not where it was paused
    else if (video.ended) video.currentTime = 0;
    play();
    show();
  }
  function mute(on = !video.muted) {
    video.muted = on;
    if (!on && video.volume === 0) video.volume = 0.8;
    show();
  }
  function full() {
    if (document.fullscreenElement) document.exitFullscreen();
    else if (root.requestFullscreen) root.requestFullscreen().catch(() => {});
    else video.webkitEnterFullscreen?.();
  }

  video.volume = 0.8;
  const clock = (s) => (s >= 3600 ? `${Math.floor(s / 3600)}:${String(Math.floor(s / 60) % 60).padStart(2, '0')}` : Math.floor(s / 60)) + ':' + String(Math.floor(s) % 60).padStart(2, '0');
  let dragging = false;
  function position(t = video.currentTime) {
    if (!source) return;
    const whole = Number.isFinite(video.duration) && video.duration > 0 ? video.duration : Number(say.seconds);
    if (!dragging) { seek.max = Math.floor(whole); seek.value = t; }
    seek.setAttribute('aria-valuetext', clock(t));
    seek.style.setProperty('--at', `${100 * t / whole}%`);
    el('time').textContent = `${clock(t)} / ${clock(whole)}`;
  }
  function jump(t) {
    at = Math.max(0, t);
    if (started) video.currentTime = Math.min(at, video.duration - 0.5);
    else if (!wanted) { wanted = true; video.muted = false; check(); }
  }
  if (source) {
    seek.addEventListener('input', () => { dragging = true; position(Number(seek.value)); });
    seek.addEventListener('change', () => { dragging = false; jump(Number(seek.value)); });
    video.addEventListener('timeupdate', () => { if (started) { at = video.currentTime; if (!dragging) position(); } });
    video.addEventListener('ended', () => { wanted = false; show(); });
    video.addEventListener('loadedmetadata', () => { if (native && at) video.currentTime = at; });
  }

  video.addEventListener('playing', () => { started = true; failures = 0; flag('wait', false); show(); });
  video.addEventListener('waiting', () => flag('wait', true));
  video.addEventListener('timeupdate', () => { if (!video.paused) flag('wait', false); follow(); });
  for (const e of ['play', 'pause', 'volumechange']) video.addEventListener(e, show);
  video.addEventListener('error', () => { if (!hls && video.src) again(say.problem); });
  document.addEventListener('fullscreenchange', show);
  addEventListener('pagehide', goodbye);

  let quiet = 0;
  const active = () => {
    flag('quiet', false);
    clearTimeout(quiet);
    quiet = setTimeout(() => flag('quiet', !video.paused && !root.querySelector('.bar :focus-visible')), 2500);
  };
  for (const e of ['pointermove', 'pointerdown', 'focusin', 'keydown']) root.addEventListener(e, active);

  video.addEventListener('click', () => {
    if (matchMedia('(hover: none)').matches) return; // a tap only shows the controls
    toggle();
  });
  video.addEventListener('dblclick', full);
  el('big').addEventListener('click', toggle);
  el('play').addEventListener('click', toggle);
  el('mute').addEventListener('click', () => mute());
  el('sound').addEventListener('click', () => mute(false));
  el('live')?.addEventListener('click', () => { toLive(); if (video.paused) toggle(); });
  el('full').addEventListener('click', full);
  const volume = el('volume');
  volume.addEventListener('input', () => { video.volume = volume.value / 100; video.muted = volume.value === '0'; });
  if (document.pictureInPictureEnabled) {
    el('small').hidden = false;
    el('small').addEventListener('click', () => (document.pictureInPictureElement ? document.exitPictureInPicture() : video.requestPictureInPicture()).catch(() => {}));
  }
  root.addEventListener('keydown', (e) => {
    if (e.ctrlKey || e.altKey || e.metaKey || e.target.closest('input:not(#seek),select')) return;
    const k = e.key.toLowerCase();
    if ((k === ' ' || k === 'k') && !e.target.closest('button')) toggle();
    else if (k === 'm') mute();
    else if (k === 'f') full();
    else if (source && (k === 'arrowleft' || k === 'arrowright')) jump(video.currentTime + (k === 'arrowleft' ? -10 : 10));
    else return;
    e.preventDefault();
  });

  notice('');
  show();
  check();
})();
