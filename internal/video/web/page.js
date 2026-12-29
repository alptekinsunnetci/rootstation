// Everything on the page of a video station besides the player, see video.js.
(() => {
  const el = (id) => document.getElementById(id);
  const lang = document.documentElement.lang;
  for (const t of document.querySelectorAll('time[datetime]')) {
    t.textContent = new Date(t.dateTime).toLocaleString(lang, { dateStyle: t.hasAttribute('data-long') ? 'long' : 'medium', timeStyle: 'short' });
  }
  const state = el('state'), viewers = el('viewers'), name = document.title;
  if (state) document.addEventListener('station', ({ detail: d }) => {
    state.hidden = false;
    state.textContent = d.online ? state.dataset.live : state.dataset.off;
    state.classList.toggle('live', d.online);
    viewers.hidden = !(d.viewers > 0);
    if (d.viewers > 0) viewers.querySelector('b').textContent = d.viewers.toLocaleString(lang);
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
    const url = location.origin + location.pathname + location.search;
    try {
      if (navigator.share) return await navigator.share({ title: name, url });
      await navigator.clipboard.writeText(url);
      toast(el('share').dataset.copied);
    } catch (e) {
      if (e.name !== 'AbortError') toast(url); // no permission, or an address without HTTPS
    }
  });
})();
