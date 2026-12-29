// Everything on a station's page besides the player itself, see player.js.
(() => {
  const el = (id) => document.getElementById(id);
  const root = el('player');
  const lang = document.documentElement.lang;
  const state = el('state'), title = el('title'), recent = el('recent'), listeners = el('listeners');

  function song(node, text) {
    const cut = text.indexOf(' - ');
    const b = document.createElement('b');
    b.textContent = cut > 0 ? text.slice(cut + 3) : text;
    node.replaceChildren(b, ...(cut > 0 ? [text.slice(0, cut)] : []));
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
    recent.replaceChildren(...list.map((s) => {
      const li = document.createElement('li'), time = document.createElement('time'), text = document.createElement('span');
      time.dateTime = s.at;
      time.textContent = clock.format(new Date(s.at));
      text.textContent = s.title;
      li.append(time, text);
      return li;
    }));
  });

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
