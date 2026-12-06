import { DEFAULT_API_BASE, DEFAULT_VERSION, PROVIDER_BY_ID, PLATFORM_BY_ID } from '../assets/config.js';
import { copyText, toast, shellQuote } from '../assets/ui.js';
import { loadView, urlsFor, imageRouteFor, imagesByScale, pickImage, normaliseBase } from './api.js';
import { buildIndex, shadowedKeys, tokenize } from './chat.js';

{
  // Providers offered (in canonical order) and the default selection follow
  // the platform; Kick is experimental and v2 only.
  const canon = (platform) => PLATFORM_BY_ID[platform].providers;
  const DEFAULTS = { platform: 'twitch', channel: 'xqc', global: true, size: 2, q: '', v: DEFAULT_VERSION, api: DEFAULT_API_BASE };
  const BATCH = 180;
  const MEDIA_PX = { 1: 32, 2: 56, 3: 84, 4: 112 };
  const USER_COLORS = ['#bf94ff', '#4fd3e6', '#ff6b81', '#8fdc6a', '#ffca5f', '#ff9e5e'];

  const $ = (id) => document.getElementById(id);
  const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  const fmt = new Intl.NumberFormat('en');
  const pname = (id) => PROVIDER_BY_ID[id]?.name || id;
  const pshort = (id) => PROVIDER_BY_ID[id]?.short || id;

  const el = {
    form: $('controls'), channel: $('channel'), global: $('global'), apiBase: $('api-base'), settings: $('settings'),
    who: $('who'), dist: $('dist'), status: $('status'), grid: $('grid'), more: $('more'), empty: $('empty'),
    filter: $('filter'), count: $('result-count'), reqs: $('reqs'), rate: $('rate'), reqPanel: $('req-panel'),
    log: $('chat-log'), draft: $('chat-draft'), chatForm: $('chat-form'), msg: $('msg'), matches: $('matches'),
    precedence: $('precedence'), dialog: $('details'), prefix: $('channel-prefix'), hint: $('channel-hint'), kickNote: $('kick-note'),
  };

  // ---------- state <-> URL ----------

  function readState() {
    const q = new URLSearchParams(location.search);
    const size = Number(q.get('size')?.replace('x', ''));
    const v = q.get('v') === 'v2' ? 'v2' : q.get('v') === 'v1' ? 'v1' : DEFAULTS.v;
    // v1 is Twitch-only.
    const platform = v === 'v2' && PLATFORM_BY_ID[q.get('platform')] ? q.get('platform') : DEFAULTS.platform;
    const providers = (q.get('providers') || '').split(/[.,]/).map((s) => s.trim().toLowerCase()).filter((p, i, a) => canon(platform).includes(p) && a.indexOf(p) === i);
    return {
      platform,
      channel: q.has('channel') ? cleanChannel(q.get('channel')) : DEFAULTS.channel,
      providers: q.has('providers') ? providers : [...canon(platform)],
      global: q.has('global') ? !['0', 'false', 'no'].includes(q.get('global')) : DEFAULTS.global,
      size: [1, 2, 3, 4].includes(size) ? size : DEFAULTS.size,
      q: q.get('q') || '',
      v,
      api: q.get('api') ? normaliseBase(q.get('api')) : DEFAULTS.api,
    };
  }

  function writeState() {
    const q = new URLSearchParams();
    if (state.platform !== DEFAULTS.platform) q.set('platform', state.platform);
    q.set('channel', state.channel);
    if (state.providers.join() !== canon(state.platform).join()) q.set('providers', state.providers.join(','));
    if (state.global !== DEFAULTS.global) q.set('global', state.global ? '1' : '0');
    if (state.size !== DEFAULTS.size) q.set('size', `${state.size}x`);
    if (state.q) q.set('q', state.q);
    if (state.v !== DEFAULTS.v) q.set('v', state.v);
    if (state.api !== DEFAULTS.api) q.set('api', state.api);
    const next = `${location.pathname}?${q.toString().replace(/%2C/g, ',').replace(/%3A/g, ':').replace(/%2F/g, '/')}`;
    if (next !== location.pathname + location.search) history.replaceState(null, '', next);
  }

  /** Accept "xqc", "@xqc", "twitch.tv/xqc", "kick.com/xqc" or a full channel URL. */
  function cleanChannel(raw) {
    let s = String(raw || '').trim();
    const m = s.match(/(?:twitch\.tv\/(?:popout\/)?|kick\.com\/)([^/?#\s]+)/i);
    if (m) s = m[1];
    return s.replace(/^@/, '');
  }

  let state = readState();
  let view = null; // last successful normalised view
  let index = new Map(); // code -> { emote, shadows }
  let shadowed = new Map(); // key -> winning emote
  let filtered = [];
  let shown = 0;
  let inflight = null;
  let userChatted = false;

  // ---------- controls ----------

  function syncControls() {
    const pl = PLATFORM_BY_ID[state.platform];
    for (const r of el.form.querySelectorAll('input[name=platform]')) {
      r.checked = r.value === state.platform;
      r.disabled = state.v === 'v1' && r.value !== DEFAULTS.platform; // v1 is Twitch-only
    }
    el.prefix.textContent = pl.host;
    el.channel.placeholder = state.platform === 'kick' ? 'channel slug' : 'login or user id';
    el.hint.textContent = state.platform === 'kick'
      ? 'Kick channel slug. Leave empty for global emotes only.'
      : `Login or numeric id. Leave empty for global emotes only.${state.v === 'v1' ? ' v1 is Twitch-only.' : ''}`;
    el.kickNote.hidden = !pl.experimental;
    for (const chip of el.form.querySelectorAll('#provider-chips .chip')) chip.hidden = !pl.providers.includes(chip.dataset.p);
    el.channel.value = state.channel;
    for (const cb of el.form.querySelectorAll('input[name=provider]')) cb.checked = state.providers.includes(cb.value);
    el.global.checked = state.global;
    for (const r of el.form.querySelectorAll('input[name=size]')) r.checked = Number(r.value) === state.size;
    for (const r of el.form.querySelectorAll('input[name=version]')) r.checked = r.value === state.v;
    el.apiBase.value = state.api;
    el.filter.value = state.q;
    if (state.v !== DEFAULTS.v || state.api !== DEFAULTS.api) el.settings.open = true;
  }

  let debounce = 0;
  el.channel.addEventListener('input', () => {
    clearTimeout(debounce);
    debounce = setTimeout(() => {
      state.channel = cleanChannel(el.channel.value);
      load();
    }, 450);
  });
  el.form.addEventListener('submit', (ev) => {
    ev.preventDefault();
    clearTimeout(debounce);
    state.channel = cleanChannel(el.channel.value);
    el.channel.value = state.channel;
    load();
  });
  el.form.addEventListener('change', (ev) => {
    const t = ev.target;
    if (t.name === 'platform') {
      state.platform = t.value;
      state.providers = [...canon(state.platform)];
      syncControls();
      load();
    } else if (t.name === 'provider') {
      // keep the user's order; a newly enabled provider goes last (highest precedence)
      state.providers = t.checked ? [...state.providers.filter((p) => p !== t.value), t.value] : state.providers.filter((p) => p !== t.value);
      load();
    } else if (t.name === 'global') {
      state.global = t.checked;
      load();
    } else if (t.name === 'size') {
      state.size = Number(t.value);
      writeState();
      renderGrid(true);
      renderChat();
    } else if (t.name === 'version') {
      state.v = t.value;
      if (state.v === 'v1' && state.platform !== DEFAULTS.platform) {
        state.platform = DEFAULTS.platform;
        state.providers = [...canon(state.platform)];
      }
      syncControls();
      load();
    } else if (t.name === 'api') {
      applyBase();
    }
  });
  el.apiBase.addEventListener('keydown', (ev) => {
    if (ev.key === 'Enter') {
      ev.preventDefault();
      applyBase();
    }
  });
  function applyBase() {
    const v = normaliseBase(el.apiBase.value) || DEFAULTS.api;
    try {
      const u = new URL(v);
      if (!/^https?:$/.test(u.protocol)) throw new Error();
    } catch {
      setStatus('error', 'The API base URL must be an absolute http(s) URL, like https://emotes.adamcy.pl.');
      return;
    }
    state.api = v;
    el.apiBase.value = v;
    load();
  }
  $('reset-settings').addEventListener('click', () => {
    state.api = DEFAULTS.api;
    state.v = DEFAULTS.v;
    syncControls();
    load();
  });

  el.filter.addEventListener('input', () => {
    state.q = el.filter.value.trim();
    writeState();
    renderGrid(true);
  });

  // ---------- loading ----------

  function setStatus(kind, message) {
    el.status.className = `status status-${kind}`;
    el.status.replaceChildren();
    if (!message) return;
    if (kind === 'loading') {
      const s = document.createElement('span');
      s.className = 'spinner';
      s.setAttribute('aria-hidden', 'true');
      el.status.append(s);
    }
    el.status.append(message);
    el.status.setAttribute('role', kind === 'error' ? 'alert' : 'status');
  }

  async function load() {
    writeState();
    inflight?.abort();
    const ctl = new AbortController();
    inflight = ctl;

    let problem = null;
    if (state.channel && !PLATFORM_BY_ID[state.platform].login.test(state.channel)) {
      problem = [state.platform === 'kick'
        ? `“${state.channel}” is not a valid Kick channel slug. Use letters, digits, hyphens and underscores (up to 40).`
        : `“${state.channel}” is not a valid Twitch login. Use letters, digits and underscores (up to 25), or a numeric user id.`, 'error'];
    } else if (!state.providers.length) problem = ['Pick at least one provider.', 'info'];
    else if (!state.channel && !state.global) problem = ['Enter a channel, or switch on global emotes.', 'info'];
    if (problem) {
      renderRequests([]);
      return fail(...problem);
    }

    renderRequests(Object.values(urlsFor(params())).map((url) => ({ url, pending: true })));
    setStatus('loading', state.channel ? `Loading emotes for ${state.channel}…` : 'Loading global emotes…');
    el.grid.setAttribute('aria-busy', 'true');
    try {
      const v = await loadView({ ...params(), signal: ctl.signal });
      if (ctl.signal.aborted) return;
      view = v;
      setStatus('ok', '');
      renderAll();
    } catch (err) {
      if (err.name === 'AbortError' || ctl.signal.aborted) return;
      view = null;
      if (err.requests) renderRequests(err.requests);
      fail(err.message || 'Something went wrong.', 'error', err.kind);
    } finally {
      if (inflight === ctl) el.grid.removeAttribute('aria-busy');
    }
  }

  function params() {
    return { base: state.api, version: state.v, platform: state.platform, channel: state.channel, providers: state.providers, includeGlobal: state.global };
  }

  function fail(message, kind = 'error') {
    inflight?.abort();
    view = null;
    setStatus(kind, message);
    renderAll();
  }

  // ---------- rendering ----------

  function renderAll() {
    const emotes = view?.emotes || [];
    index = buildIndex(emotes, state.providers);
    shadowed = shadowedKeys(index);
    renderSummary();
    if (view) renderRequests(view.requests);
    renderGrid(true);
    if (!userChatted) seedChat();
    renderChat();
  }

  function renderSummary() {
    if (!view) {
      el.who.innerHTML = '';
      el.dist.innerHTML = '';
      el.who.parentElement.hidden = true;
      return;
    }
    el.who.parentElement.hidden = false;
    const c = view.channel;
    el.who.innerHTML = c
      ? `<img class="avatar" src="${esc(c.avatar || '')}" alt="" width="44" height="44" loading="lazy" decoding="async">
         <div><p class="who-name">${esc(c.displayName)}</p><p class="who-meta">@${esc(c.login)} <span>id ${esc(c.id)}</span></p></div>`
      : `<div class="avatar avatar-global" aria-hidden="true">G</div><div><p class="who-name">Global emotes</p><p class="who-meta">No channel selected</p></div>`;
    const av = el.who.querySelector('img.avatar');
    av?.addEventListener('error', () => av.replaceWith(Object.assign(document.createElement('div'), { className: 'avatar avatar-global', textContent: (c.displayName || '?')[0].toUpperCase() })));

    const total = view.emotes.length;
    const rows = state.providers.map((p) => {
      const ch = view.providers.find((x) => x.name === p && x.scope === 'channel');
      const gl = view.providers.find((x) => x.name === p && x.scope === 'global');
      const n = (ch?.count || 0) + (gl?.count || 0);
      const bad = [ch, gl].filter((x) => x && x.status !== 'ok').map((x) => `${x.scope} ${x.status.replace('_', ' ')}`);
      return { p, ch, gl, n, bad };
    });
    const bar = rows
      .filter((r) => r.n)
      .map((r) => `<span data-p="${r.p}" style="flex-grow:${r.n}" title="${esc(pname(r.p))}: ${r.n}"></span>`)
      .join('');
    const cell = (x, on) => (on && x ? fmt.format(x.count) : '–');
    el.dist.innerHTML = `
      <div class="dist-top"><span class="dist-total"><strong>${fmt.format(total)}</strong> emote${total === 1 ? '' : 's'}</span>
      <span class="hint">${shadowed.size ? `${fmt.format(shadowed.size)} hidden by a same-name emote` : 'no name clashes'}</span></div>
      <div class="bar" aria-hidden="true">${bar || '<span class="bar-empty"></span>'}</div>
      <ul class="legend">${rows
        .map((r) => `<li><span class="pbadge" data-p="${r.p}">${esc(pname(r.p))}</span>
          ${state.channel ? `<span class="legend-n"><strong>${cell(r.ch, true)}</strong> channel</span>` : ''}
          ${state.global ? `<span class="legend-n"><strong>${cell(r.gl, true)}</strong> global</span>` : ''}
          ${r.bad.length ? `<span class="warn">${esc(r.bad.join(', '))}</span>` : ''}</li>`)
        .join('')}</ul>`;
  }

  function renderRequests(list) {
    el.reqs.innerHTML = list
      .map((r, i) => {
        const st = r.pending ? '<span class="pill">…</span>' : `<span class="pill ${r.status >= 200 && r.status < 300 ? 'pill-ok' : 'pill-err'}">${r.status || 'ERR'}</span>`;
        const timing = r.pending ? 'pending' : r.cached ? 'from cache' : `${fmt.format(r.ms)} ms`;
        return `<li>
          <div class="req-line">${st}<code class="req-url">GET ${esc(r.url)}</code></div>
          <div class="req-meta"><span>${timing}</span><button class="btn btn-sm" type="button" data-curl="${i}">Copy curl</button></div>
        </li>`;
      })
      .join('');
    el.reqs.querySelectorAll('[data-curl]').forEach((b) =>
      b.addEventListener('click', () => copyText(`curl -s ${shellQuote(list[Number(b.dataset.curl)].url)}`, 'curl command copied')),
    );
    const last = [...list].reverse().find((r) => r.rate && !r.cached);
    if (list.some((r) => r.pending)) el.rate.textContent = '';
    else if (last?.rate?.remaining != null) el.rate.textContent = `X-RateLimit-Remaining: ${last.rate.remaining}${last.rate.limit != null ? ` of ${last.rate.limit}` : ''}`;
    else if (last) el.rate.textContent = 'Rate-limit headers not exposed to browsers by this server';
    else if (list.length && list.every((r) => r.cached)) el.rate.textContent = 'Served from this page’s cache';
    else el.rate.textContent = '';
  }

  function sortedEmotes() {
    const order = (e) => (e.scope === 'channel' ? 0 : 100) + state.providers.indexOf(e.provider);
    return (view?.emotes || []).map((e, i) => [order(e), i, e]).sort((a, b) => a[0] - b[0] || a[1] - b[1]).map((x) => x[2]);
  }

  function renderGrid(reset) {
    if (reset) {
      const q = state.q.toLowerCase();
      filtered = sortedEmotes().filter((e) => !q || e.code.toLowerCase().includes(q));
      shown = 0;
      el.grid.innerHTML = '';
      el.grid.style.setProperty('--media', `${MEDIA_PX[state.size]}px`);
    }
    const next = filtered.slice(shown, shown + BATCH);
    el.grid.insertAdjacentHTML('beforeend', next.map(tileHTML).join(''));
    shown += next.length;
    const left = filtered.length - shown;
    el.more.hidden = left <= 0;
    el.more.textContent = `Show ${fmt.format(Math.min(left, BATCH))} more (${fmt.format(left)} left)`;
    const total = view?.emotes.length || 0;
    el.count.textContent = view ? (state.q ? `${fmt.format(filtered.length)} of ${fmt.format(total)} match` : `${fmt.format(total)} total`) : '';
    el.empty.hidden = filtered.length > 0;
    el.empty.textContent = !view
      ? 'No emotes loaded.'
      : total
        ? `No emote code contains “${state.q}”.`
        : 'Nothing here: this channel has no emotes on the selected providers.';
  }

  function tileHTML(e) {
    const img = pickImage(e, state.size);
    const px = MEDIA_PX[state.size];
    const lost = shadowed.get(e.key);
    const label = `${e.code}, ${pname(e.provider)} ${e.scope}${lost ? `, hidden by ${pname(lost.provider)} ${lost.scope}` : ''}`;
    return `<div class="tile${lost ? ' shadowed' : ''}" role="listitem" data-key="${esc(e.key)}">
      <button class="tile-main" type="button" data-act="details" aria-label="${esc(label)}">
        <span class="tile-media">${img ? `<img class="emote-img" src="${esc(img.url)}" alt="" width="${px}" height="${px}" loading="lazy" decoding="async">` : ''}</span>
        <span class="tile-code">${esc(e.code)}</span>
        <span class="tile-meta"><span class="pbadge" data-p="${esc(e.provider)}">${esc(pshort(e.provider))}</span>${e.scope === 'global' ? '<span class="scope">global</span>' : ''}${e.zeroWidth ? '<span class="scope">zero-width</span>' : ''}${lost ? `<span class="tile-lost" title="Hidden by the ${esc(pname(lost.provider))} ${lost.scope} emote with the same code">hidden</span>` : ''}</span>
      </button>
      <button class="tile-copy" type="button" tabindex="-1" data-act="copy" title="Copy code" aria-label="Copy ${esc(e.code)}"><svg viewBox="0 0 16 16" aria-hidden="true"><path d="M5 2h7a2 2 0 0 1 2 2v7h-1.5V4a.5.5 0 0 0-.5-.5H5z"/><rect x="2" y="5" width="8.5" height="9" rx="1.5"/></svg></button>
    </div>`;
  }

  el.more.addEventListener('click', () => renderGrid(false));
  const moreObserver = new IntersectionObserver((entries) => {
    if (entries.some((x) => x.isIntersecting) && !el.more.hidden) renderGrid(false);
  }, { rootMargin: '600px' });
  moreObserver.observe(el.more);

  // Broken images: emote CDNs can be blocked by ad blockers or networks.
  el.grid.addEventListener('error', (ev) => {
    const img = ev.target;
    if (!(img instanceof HTMLImageElement)) return;
    const media = img.parentElement;
    const code = media.closest('.tile')?.querySelector('.tile-code')?.textContent || '?';
    media.classList.add('broken');
    media.title = 'Image could not be loaded';
    media.textContent = code.slice(0, 2);
  }, true);

  el.grid.addEventListener('click', (ev) => {
    const btn = ev.target.closest('button[data-act]');
    if (!btn) return;
    const key = btn.closest('.tile').dataset.key;
    const e = view?.emotes.find((x) => x.key === key);
    if (!e) return;
    if (btn.dataset.act === 'copy') copyText(e.code, `Copied “${e.code}”`);
    else openDetails(e, btn);
  });

  // ---------- details dialog ----------

  let returnFocus = null;
  function openDetails(e, from) {
    returnFocus = from;
    const by = imagesByScale(e);
    const biggest = [...by.values()].at(-1);
    const lost = shadowed.get(e.key);
    const hit = index.get(e.code);
    $('d-code').textContent = e.code;
    $('d-hero').innerHTML = biggest ? `<img class="emote-img" src="${esc(biggest.url)}" alt="${esc(e.code)}" width="112" height="112" decoding="async">` : '';
    const tags = [
      `<span class="pbadge" data-p="${esc(e.provider)}">${esc(pname(e.provider))}</span>`,
      `<span class="tag">${e.scope === 'global' ? 'Global' : 'Channel'}</span>`,
      e.animated === true ? '<span class="tag">Animated</span>' : '',
      e.zeroWidth ? '<span class="tag">Zero-width</span>' : '',
      e.id ? `<span class="tag mono">id ${esc(e.id)}</span>` : '',
    ];
    $('d-tags').innerHTML = tags.join('');
    const note = lost
      ? `<p class="d-note warn">In chat this code shows the ${esc(pname(lost.provider))} ${lost.scope} emote instead, which takes precedence.</p>`
      : hit?.shadows.length
        ? `<p class="d-note">Wins over ${hit.shadows.map((s) => `${esc(pname(s.provider))} ${s.scope}`).join(', ')} with the same code.</p>`
        : '';
    const sel = pickImage(e, state.size);
    $('d-actions').innerHTML = `${note}<div class="d-btns">
      <button class="btn btn-primary" type="button" data-copy-text="${esc(e.code)}" data-label="Copied “${esc(e.code)}”">Copy code</button>
      ${sel ? `<button class="btn" type="button" data-copy-text="${esc(sel.url)}" data-label="Image URL copied">Copy ${sel.scale}x image URL</button>` : ''}</div>`;
    $('d-sizes').innerHTML = [...by.values()]
      .map((img) => {
        const h = 28 * img.scale;
        const dims = img.width && img.height ? `${img.width}×${img.height}px` : `${h}px tall`;
        const fmtd = [img.format, img.animated ? 'animated' : null, img.theme].filter(Boolean).join(', ');
        return `<li>
          <div class="d-size-img"><img class="emote-img" src="${esc(img.url)}" alt="${esc(e.code)} at ${img.scale}x" width="${Math.min(h, 112)}" height="${Math.min(h, 112)}" style="--h:${Math.min(h, 112)}px" loading="lazy" decoding="async"></div>
          <div class="d-size-meta"><strong>${img.scale}x</strong> <span class="hint">${dims}${fmtd ? `, ${esc(fmtd)}` : ''}</span><code class="d-url">${esc(img.url)}</code></div>
          <button class="btn btn-sm" type="button" data-copy-text="${esc(img.url)}" data-label="${img.scale}x URL copied">Copy URL</button>
        </li>`;
      })
      .join('');
    const route = sel ? imageRouteFor({ base: state.api, version: state.v, platform: state.platform, channel: view?.channel?.login || state.channel }, e, sel.scale) : null;
    const snippet = route ? `<img src="${route}" alt="${e.code}" height="28">` : '';
    $('d-route').innerHTML = route
      ? `<h3 class="d-sub">Embed through the API</h3><div class="code"><div class="code-label">HTML<button class="btn btn-sm" type="button" data-copy-text="${esc(snippet)}" data-label="Snippet copied">Copy</button></div><pre class="wrap-pre">${esc(snippet)}</pre></div>`
      : `<p class="hint d-note">v1 has no redirect route for global emotes; use the image URL above.</p>`;
    el.dialog.querySelectorAll('.d-size-img img, .d-hero img').forEach((img) => img.addEventListener('error', () => img.parentElement.classList.add('broken'), { once: true }));
    el.dialog.showModal();
    el.dialog.querySelector('.d-btns .btn')?.focus();
  }
  el.dialog.addEventListener('click', (ev) => {
    const b = ev.target.closest('[data-copy-text]');
    if (b) copyText(b.dataset.copyText, b.dataset.label || 'Copied');
    else if (ev.target === el.dialog) el.dialog.close(); // backdrop click
  });
  el.dialog.addEventListener('close', () => returnFocus?.focus());

  // ---------- chat preview ----------

  const chatLines = []; // { user, color, text }

  function seedChat() {
    chatLines.length = 0;
    if (!view || !view.emotes.length) return;
    const winners = [...index.values()].map((x) => x.emote);
    const pick = (pred) => winners.find(pred);
    const ch = winners.filter((e) => e.scope === 'channel' && !e.zeroWidth);
    const a = ch[0] || pick((e) => !e.zeroWidth);
    const b = ch[1] || pick((e) => !e.zeroWidth && e !== a);
    const g = pick((e) => e.code === 'Kappa') || pick((e) => e.scope === 'global' && !e.zeroWidth);
    const zw = pick((e) => e.zeroWidth);
    const name = view.channel?.displayName || 'streamer';
    if (a) chatLines.push({ user: name, color: USER_COLORS[0], text: `hi chat ${a.code}` });
    if (b) chatLines.push({ user: 'lurker_42', color: USER_COLORS[1], text: `${b.code} ${b.code} ${b.code}` });
    if (zw && a) chatLines.push({ user: 'kasia_mod', color: USER_COLORS[2], text: `${a.code} ${zw.code} stacked` });
    const draft = [a?.code, 'that was close', g?.code].filter(Boolean).join(' ');
    el.msg.value = draft;
  }

  function lineHTML(text) {
    return tokenize(text, index)
      .map((t) => {
        if (t.type === 'space') return ' ';
        if (t.type === 'text') return esc(t.text);
        const one = (tok, cls) => {
          const e = tok.hit.emote;
          const img = pickImage(e, Math.max(2, Math.min(state.size, 4)));
          const by = tok.hit.shadows.length ? `, over ${tok.hit.shadows.map((s) => `${pname(s.provider)} ${s.scope}`).join(', ')}` : '';
          const title = `${e.code}: ${pname(e.provider)} ${e.scope}${by}`;
          const w = img?.width && img?.height ? Math.round((28 * img.width) / img.height) : 28;
          return img
            ? `<img class="emote ${cls}" src="${esc(img.url)}" alt="${esc(e.code)}" title="${esc(title)}" width="${w}" height="28" decoding="async">`
            : `<span class="emote-fallback ${cls}" title="${esc(title)}">${esc(e.code)}</span>`;
        };
        if (!t.overlays.length) return one(t, '');
        return `<span class="emote-stack">${one(t, '')}${t.overlays.map((o) => one(o, 'emote-zw')).join('')}</span>`;
      })
      .join('');
  }

  function renderChat() {
    el.precedence.textContent = state.providers.length > 1 || state.global
      ? `Name clashes: ${state.global ? 'channel beats global, then ' : ''}${state.providers.map(pshort).join(' < ')}`
      : '';
    el.log.innerHTML = chatLines.length
      ? chatLines.map((l) => `<p class="chat-line"><span class="chat-user" style="color:${l.color}">${esc(l.user)}</span>: ${lineHTML(l.text)}</p>`).join('')
      : `<p class="hint chat-empty">${view ? 'Type a message below. Words that match an emote code turn into the emote.' : 'Load a channel to try its emotes here.'}</p>`;
    el.log.scrollTop = el.log.scrollHeight;
    renderDraft();
  }

  function renderDraft() {
    const text = el.msg.value;
    el.draft.innerHTML = text.trim() ? `<p class="chat-line"><span class="chat-user" style="color:var(--purple-ink)">you</span>: ${lineHTML(text)} <span class="draft-tag">preview</span></p>` : '';
    const seen = new Set();
    const items = [];
    for (const t of tokenize(text, index)) {
      for (const tok of t.type === 'emote' ? [t, ...t.overlays] : []) {
        if (seen.has(tok.text)) continue;
        seen.add(tok.text);
        const e = tok.hit.emote;
        const over = tok.hit.shadows.map((s) => `${pshort(s.provider)} ${s.scope}`).join(', ');
        items.push(`<li><code>${esc(e.code)}</code> <span class="pbadge" data-p="${esc(e.provider)}">${esc(pshort(e.provider))}</span> <span class="hint">${e.scope}${e.zeroWidth ? ', zero-width' : ''}${over ? `, wins over ${esc(over)}` : ''}</span></li>`);
      }
    }
    el.matches.innerHTML = items.join('');
  }

  el.msg.addEventListener('input', renderDraft);
  el.chatForm.addEventListener('submit', (ev) => {
    ev.preventDefault();
    const text = el.msg.value.trim();
    if (!text) return;
    userChatted = true;
    chatLines.push({ user: 'you', color: 'var(--purple-ink)', text });
    if (chatLines.length > 60) chatLines.shift();
    el.msg.value = '';
    renderChat();
  });
  el.log.addEventListener('error', (ev) => {
    if (ev.target instanceof HTMLImageElement) replaceBroken(ev.target);
  }, true);
  el.draft.addEventListener('error', (ev) => {
    if (ev.target instanceof HTMLImageElement) replaceBroken(ev.target);
  }, true);
  function replaceBroken(img) {
    const chip = document.createElement('span');
    chip.className = `emote-fallback ${img.classList.contains('emote-zw') ? 'emote-zw' : ''}`;
    chip.textContent = img.alt;
    chip.title = `${img.title} (image could not be loaded)`;
    img.replaceWith(chip);
  }

  // ---------- boot ----------

  if (matchMedia('(max-width: 900px)').matches) el.reqPanel.open = false;
  syncControls();
  load();
}
