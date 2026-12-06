import { DEFAULT_API_BASE } from './config.js';
import { copyText, watchBrokenImages } from './ui.js';

// Copy buttons: data-copy holds the id of the <pre> to copy.
document.addEventListener('click', (ev) => {
  const btn = ev.target.closest('button[data-copy]');
  if (!btn) return;
  const src = document.getElementById(btn.dataset.copy);
  if (src) copyText(src.textContent.trim(), 'Copied to clipboard');
});

watchBrokenImages(document.getElementById('hero-chat'));

// Live global-set sizes per provider: one request for all four.
const note = document.getElementById('count-note');
const cells = document.querySelectorAll('#provider-list [data-count]');
const fmt = new Intl.NumberFormat('en');
const ctl = new AbortController();
const timer = setTimeout(() => ctl.abort(), 10000);

fetch(`${DEFAULT_API_BASE}/v1/global/emotes/all`, { signal: ctl.signal })
  .then((r) => {
    if (!r.ok) throw new Error(`HTTP ${r.status}`);
    return r.json();
  })
  .then((list) => {
    const counts = [0, 0, 0, 0];
    for (const e of list) if (counts[e.provider] !== undefined) counts[e.provider] += 1;
    for (const cell of cells) {
      const n = counts[Number(cell.dataset.count)];
      cell.textContent = `${fmt.format(n)} emote${n === 1 ? '' : 's'}`;
    }
    note.textContent = `Global set sizes were read live from ${new URL(DEFAULT_API_BASE).host} just now.`;
  })
  .catch(() => {
    for (const cell of cells) cell.textContent = '–';
    note.textContent = 'The live global counts could not be loaded right now.';
  })
  .finally(() => clearTimeout(timer));
