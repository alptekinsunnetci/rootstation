// Everything on a station's page besides the player itself, see player.js.
(() => {
  const el = (id) => document.getElementById(id);
  const root = el('player');
  const lang = document.documentElement.lang;
  const state = el('state'), title = el('title'), recent = el('recent'), listeners = el('listeners');

  function song(node, text) {
    const [, artist, name] = text.match(/^(.+?)(?:\s+[-–—]\s+|[-–—]\s+)(.+)$/) ?? [];
    const b = document.createElement('b');
    b.textContent = name ?? text;
    node.replaceChildren(b, ...(artist ? [artist] : []));
  }

  let shown = '';
  document.addEventListener('nowplaying', ({ detail: d }) => {
    state.hidden = false;
    state.textContent = d.online ? state.dataset.live : state.dataset.off;
    state.classList.toggle('live', d.online);
    const now = d.online ? d.title : '';
    if (title.dataset.now !== now) {
      title.dataset.now = now;
      if (now) song(title, now); else title.replaceChildren();
      document.title = now ? `${now} · ${root.dataset.name}` : root.dataset.name;
    }
    listeners.hidden = !(d.listeners > 0);
    if (d.listeners > 0) listeners.textContent = `${d.listeners.toLocaleString(lang)} ${listeners.dataset.text}`;
    const list = d.recent ?? [];
    const key = JSON.stringify(list);
    if (key === shown) return;
    shown = key;
    el('empty').hidden = list.length > 0;
    const clock = new Intl.DateTimeFormat(lang, { hour: '2-digit', minute: '2-digit' });
    const rows = Math.ceil(list.length / 2);
    recent.style.setProperty('--rows', rows);
    recent.replaceChildren(...list.map((s, i) => {
      const li = document.createElement('li'), time = document.createElement('time'), text = document.createElement('span');
      time.dateTime = s.at;
      time.textContent = clock.format(new Date(s.at));
      song(text, s.title);
      li.classList.toggle('head', i === rows);
      li.classList.toggle('foot', i === rows - 1);
      li.append(time, text);
      return li;
    }));
  });

  // The station's logo and the cover of the song take turns. Without a cover
  // both sides show the logo.
  const box = el('cover');
  const fit = ({ target: i }) => i.classList.toggle('loose', Math.abs(i.naturalWidth / i.naturalHeight - 1) > 0.05);
  const logo = box.querySelector('img');
  if (logo) { // one that is not square gets some room around it
    logo.addEventListener('load', fit);
    if (logo.complete && logo.naturalWidth) fit({ target: logo });
  }
  if ('turn' in box.dataset) {
    const turn = box.firstElementChild, front = turn.firstElementChild;
    turn.append(front.cloneNode(true));
    const logos = [...turn.children].map((side) => side.firstElementChild);
    logos[1].addEventListener('load', fit);
    let cover = null, wantedCover = '', half = 0, coverShown = false;
    document.addEventListener('nowplaying', ({ detail: d }) => {
      const src = d.cover ?? '';
      if (src === wantedCover) return;
      wantedCover = src;
      cover = null;
      if (!src) return;
      const img = new Image(500, 500);
      img.alt = '';
      img.onload = () => { if (src === wantedCover) cover = img; };
      img.onerror = () => { if (src === wantedCover) wantedCover = ''; }; // asked again with the next answer
      img.src = src;
    });
    setInterval(() => {
      if (document.hidden) return;
      coverShown = !coverShown && cover !== null;
      half++;
      turn.children[half % 2].replaceChildren(coverShown ? cover : logos[half % 2]); // the side nobody sees yet
      turn.style.setProperty('--turn', `${half * 180}deg`);
      turn.classList.toggle('back', half % 2 === 1);
    }, 5000);
  }

  let hide = 0;
  function toast(text) {
    const t = el('toast');
    t.textContent = text;
    t.classList.add('show');
    clearTimeout(hide);
    hide = setTimeout(() => t.classList.remove('show'), 2500);
  }
  el('share').addEventListener('click', async () => {
    const url = location.origin + location.pathname;
    try {
      if (navigator.share) return await navigator.share({ title: root.dataset.name, url });
      await navigator.clipboard.writeText(url);
      toast(el('share').dataset.copied);
    } catch (e) {
      if (e.name !== 'AbortError') toast(url); // no permission, or an address without HTTPS
    }
  });

  let sleep = 0;
  el('timer').addEventListener('change', (e) => {
    clearTimeout(sleep);
    const minutes = Number(e.target.value);
    if (!minutes) return;
    sleep = setTimeout(() => {
      e.target.value = '0';
      if (root.classList.contains('on')) el('toggle').click();
    }, minutes * 60000);
  });
})();
