// Progressive enhancement for the table component (templates/table.html):
// re-renders the table in place as you type, sort or change options. The
// server saves the state on every request, so a reload shows the same view.
(() => {
  // Plain forms whose selects submit on change (e.g. the RF period).
  document.querySelectorAll('[data-autosubmit]').forEach(el =>
    el.addEventListener('change', () => el.form.submit()));
  const form = document.querySelector('form[data-table]');
  if (!form) return;
  const box = document.getElementById('tbl');
  const base = form.getAttribute('action');
  const isText = el => el.matches('input[type=search], input[type=text]');
  let timer, ctl;

  async function refresh(extra) {
    const params = new URLSearchParams(new FormData(form));
    for (const [k, v] of Object.entries(extra || {})) params.set(k, v);
    history.replaceState(null, '', base + '?' + params);
    params.set('partial', '1');
    if (ctl) ctl.abort();
    ctl = new AbortController();
    const active = document.activeElement;
    const keep = active && box.contains(active) && active.name ? active : null;
    const sel = keep && isText(keep) ? [keep.selectionStart, keep.selectionEnd] : null;
    const slow = setTimeout(() => box.classList.add('loading'), 250);
    try {
      const res = await fetch(base + '?' + params, { signal: ctl.signal, credentials: 'same-origin' });
      if (!res.ok) return;
      box.innerHTML = await res.text();
      if (keep) {
        const el = box.querySelector('[name="' + CSS.escape(keep.name) + '"]');
        if (el) { el.focus(); if (sel) el.setSelectionRange(sel[0], sel[1]); }
      }
    } catch (e) {
      if (e.name !== 'AbortError') console.error(e);
    } finally {
      clearTimeout(slow);
      box.classList.remove('loading');
    }
  }

  form.addEventListener('input', e => {
    if (!isText(e.target)) return;
    clearTimeout(timer);
    timer = setTimeout(refresh, 300);
  });
  form.addEventListener('change', e => { if (!isText(e.target)) refresh(); });
  form.addEventListener('submit', e => { e.preventDefault(); clearTimeout(timer); refresh(); });
  form.addEventListener('click', e => {
    const a = e.target.closest('a[data-sort], a[data-page]');
    if (!a) return;
    e.preventDefault();
    if (a.dataset.sort !== undefined) {
      form.elements.sort.value = a.dataset.sort;
      form.elements.desc.value = a.dataset.desc;
      refresh();
    } else {
      refresh({ p: a.dataset.page });
    }
  });

  // Live pages (clients): refresh periodically unless the user is typing
  // or has the column picker open.
  const every = parseInt(form.dataset.refresh || '0', 10);
  if (every > 0) {
    setInterval(() => {
      const a = document.activeElement;
      if (document.hidden || (a && form.contains(a) && isText(a)) || form.querySelector('details[open]')) return;
      refresh();
    }, every * 1000);
  }
})();
