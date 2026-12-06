// Adapter layer: talks to temotes v1 or v2 and normalises both into one
// shape so the UI never needs to know which version answered.
//
// Normalised view:
//   {
//     version: 'v1' | 'v2',
//     channel: { id, login, displayName, avatar, platform } | null,
//     providers: [{ name, scope: 'channel'|'global', status, count }],
//     emotes: [{ key, id, code, provider, scope, animated, zeroWidth, images }],
//     requests: [{ url, status, ms, cached, rate }],
//   }
//   image: { scale: 1-4, url, width, height, format, animated, theme }
//   (fields v1 does not know are null)
//
// v2 omits false booleans (`animated`, `zero_width`) and by default lists one
// format per emote; older v2 servers sent explicit `false` and every format.
// The normaliser and imagesByScale accept both.

const V1_PROVIDERS = ['twitch', '7tv', 'bttv', 'ffz'];
const FORMAT_RANK = { webp: 0, avif: 1, gif: 2, png: 3, unknown: 4 };
const PLATFORM_NAMES = { twitch: 'Twitch', kick: 'Kick' };

/** Responses cached for the session, keyed by URL (200 and 404 only). */
const cache = new Map();

export class ApiError extends Error {
  /**
   * kind: 'channel-not-found' | 'route-not-found' | 'rate-limited' |
   *       'bad-request' | 'network' | 'server'
   */
  constructor(kind, message, extra = {}) {
    super(message);
    this.name = 'ApiError';
    this.kind = kind;
    Object.assign(this, extra);
  }
}

const num = (v) => (v === null || v === '' || Number.isNaN(Number(v)) ? null : Number(v));

export function normaliseBase(base) {
  return String(base || '').trim().replace(/\/+$/, '');
}

async function getJSON(url, signal) {
  const hit = cache.get(url);
  if (hit) return { ...hit, cached: true, ms: 0 };
  const t0 = performance.now();
  let res;
  try {
    res = await fetch(url, { signal, mode: 'cors', credentials: 'omit' });
  } catch (err) {
    if (err.name === 'AbortError') throw err;
    throw new ApiError('network', `Could not reach ${new URL(url).host}. The server may be down, blocked by your network, or not sending CORS headers.`, {
      requests: [{ url, status: 0, ms: Math.round(performance.now() - t0), cached: false, rate: null }],
    });
  }
  const text = await res.text();
  let body = text;
  try {
    body = JSON.parse(text);
  } catch {
    /* keep text */
  }
  const h = res.headers;
  const entry = {
    url,
    status: res.status,
    ok: res.ok,
    body,
    contentType: h.get('content-type') || '',
    ms: Math.round(performance.now() - t0),
    cached: false,
    rate: {
      limit: num(h.get('x-ratelimit-limit')),
      remaining: num(h.get('x-ratelimit-remaining')),
      reset: num(h.get('x-ratelimit-reset')),
      retryAfter: num(h.get('retry-after')),
    },
  };
  if (res.status === 200 || res.status === 404) cache.set(url, entry);
  return entry;
}

function errorMessage(body) {
  if (body && typeof body === 'object') return body.detail || body.error || body.title || '';
  return typeof body === 'string' ? body.slice(0, 200) : '';
}

function toError(entry, version, channel, platform = 'twitch') {
  const msg = errorMessage(entry.body);
  const problem = entry.contentType.includes('problem+json');
  if (entry.status === 404) {
    const routeMissing = version === 'v1' ? msg === 'Not Found' : !problem;
    if (routeMissing) {
      return new ApiError('route-not-found', version === 'v2'
        ? 'This server does not serve v2. Check the API base URL, or switch the API version to v1 in Settings.'
        : 'This server does not know that route. Check the API base URL in Settings.');
    }
    if (version === 'v2' && msg === 'unknown platform') {
      return new ApiError('route-not-found', `This server does not serve ${PLATFORM_NAMES[platform] || platform} channels (Kick support is experimental and can be disabled).`);
    }
    return new ApiError('channel-not-found', `There is no ${PLATFORM_NAMES[platform] || platform} channel called “${channel}”.`);
  }
  if (entry.status === 429) {
    const wait = entry.rate?.retryAfter ?? entry.rate?.reset;
    return new ApiError('rate-limited', `Rate limit reached: the API allows about 60 requests a minute per IP. ${wait ? `Try again in ${wait} s.` : 'Wait a minute and try again.'}`, { retryAfter: wait });
  }
  if (entry.status >= 400 && entry.status < 500) {
    return new ApiError('bad-request', msg ? `The API rejected the request: ${msg}` : `The API rejected the request (HTTP ${entry.status}).`);
  }
  return new ApiError('server', `The API failed with HTTP ${entry.status}${msg ? `: ${msg}` : ''}. One of the upstream providers may be down.`);
}

// ---------- URL builders ----------

/** v2 channel path: Twitch keeps the short form, other platforms are explicit. */
function channelPath(platform, c) {
  return platform && platform !== 'twitch' ? `channels/${encodeURIComponent(platform)}/${c}` : `channels/${c}`;
}

export function urlsFor({ base, version, platform, channel, providers, includeGlobal }) {
  const b = normaliseBase(base);
  const c = channel ? encodeURIComponent(channel) : '';
  const out = {};
  if (version === 'v2') {
    const p = providers.join(',');
    if (c) out.channel = `${b}/v2/${channelPath(platform, c)}/emotes/${p}`;
    if (includeGlobal) out.global = `${b}/v2/global/emotes/${p}`;
  } else {
    const p = providers.join('.');
    if (c) {
      out.identity = `${b}/v1/channel/${c}/id`;
      out.channel = `${b}/v1/channel/${c}/emotes/${p}`;
    }
    if (includeGlobal) out.global = `${b}/v1/global/emotes/${p}`;
  }
  return out;
}

/** URL that redirects to an emote image, or null when the API has none. */
export function imageRouteFor({ base, version, platform, channel }, emote, scale) {
  const b = normaliseBase(base);
  const code = encodeURIComponent(emote.code);
  if (version === 'v2') {
    const where = emote.scope === 'channel' ? channelPath(platform, encodeURIComponent(channel)) : 'global';
    return `${b}/v2/${where}/emotes/${emote.provider}/${code}/image?scale=${scale}`;
  }
  if (emote.scope !== 'channel') return null; // v1 has no proxy for global emotes
  return `${b}/v1/channel/${encodeURIComponent(channel)}/emotes/${emote.provider}/proxy?emote=${code}&size=${scale}x`;
}

// ---------- normalisers ----------

function v1Emote(e, scope) {
  const provider = V1_PROVIDERS[e.provider] ?? String(e.provider);
  return {
    key: `${scope}:${provider}:${e.code}`,
    id: null,
    code: e.code,
    provider,
    scope,
    animated: null,
    zeroWidth: null,
    images: (e.urls || []).map((u) => ({
      scale: parseInt(u.size, 10) || 1,
      url: u.url,
      width: null,
      height: null,
      format: null,
      animated: null,
      theme: null,
    })),
  };
}

function v2Emote(e, scope) {
  return {
    key: `${scope}:${e.provider}:${e.id || e.code}`,
    id: e.id ?? null,
    code: e.code,
    provider: e.provider,
    scope,
    animated: e.animated === true, // omitted when false
    zeroWidth: e.zero_width === true,
    images: (e.images || []).map((i) => ({
      scale: i.scale,
      url: i.url,
      width: i.width || null,
      height: i.height || null,
      format: i.format || null,
      animated: i.animated === true, // omitted when false
      theme: i.theme || null,
    })),
  };
}

function v2Channel(c) {
  return c ? { id: String(c.id), login: c.login, displayName: c.display_name || c.login, avatar: c.avatar || null, platform: c.platform || 'twitch' } : null;
}

function counted(providers, emotes, scope) {
  return providers.map((name) => ({
    name,
    scope,
    status: 'ok',
    count: emotes.filter((e) => e.provider === name).length,
  }));
}

/** Fetch everything the explorer needs for one state. Throws ApiError. */
export async function loadView({ base, version, platform, channel, providers, includeGlobal, signal }) {
  const urls = urlsFor({ base, version, platform, channel, providers, includeGlobal });
  const keys = Object.keys(urls);
  const settled = await Promise.allSettled(keys.map((k) => getJSON(urls[k], signal)));
  const requests = [];
  const got = {};
  let firstError = null;
  settled.forEach((s, i) => {
    if (s.status === 'fulfilled') {
      const r = s.value;
      requests.push({ url: r.url, status: r.status, ms: r.ms, cached: r.cached, rate: r.rate });
      if (r.status === 200) got[keys[i]] = r.body;
      else firstError ??= toError(r, version, channel, platform);
    } else {
      const err = s.reason;
      if (err?.name === 'AbortError') throw err;
      if (err?.requests) requests.push(...err.requests);
      firstError ??= err instanceof ApiError ? err : new ApiError('network', String(err?.message || err));
    }
  });
  if (firstError) {
    firstError.requests = requests;
    throw firstError;
  }

  const view = { version, channel: null, providers: [], emotes: [], requests };
  if (version === 'v2') {
    if (got.channel) {
      view.channel = v2Channel(got.channel.channel);
      const em = (got.channel.emotes || []).map((e) => v2Emote(e, 'channel'));
      view.emotes.push(...em);
      view.providers.push(...(got.channel.providers || []).map((p) => ({ name: p.name, scope: 'channel', status: p.status, count: p.count })));
    }
    if (got.global) {
      view.emotes.push(...(got.global.emotes || []).map((e) => v2Emote(e, 'global')));
      view.providers.push(...(got.global.providers || []).map((p) => ({ name: p.name, scope: 'global', status: p.status, count: p.count })));
    }
  } else {
    if (got.identity) {
      const c = got.identity;
      view.channel = { id: String(c.id), login: c.login, displayName: c.display_name || c.login, avatar: c.avatar || null };
    }
    if (got.channel) {
      const em = got.channel.map((e) => v1Emote(e, 'channel'));
      view.emotes.push(...em);
      view.providers.push(...counted(providers, em, 'channel'));
    }
    if (got.global) {
      const em = got.global.map((e) => v1Emote(e, 'global'));
      view.emotes.push(...em);
      view.providers.push(...counted(providers, em, 'global'));
    }
  }
  return view;
}

// ---------- image selection ----------

function rank(img, emote) {
  let r = FORMAT_RANK[img.format] ?? 0;
  if (img.theme && img.theme !== 'dark') r += 10;
  if (emote.animated && img.animated === false) r += 20;
  return r;
}

/**
 * Best image per scale, as a Map(scale -> image), smallest scale first. With
 * several renditions per scale (v2 with formats=all, or an older v2 server)
 * prefer webp, the dark theme, and the animated rendition of an animated emote.
 */
export function imagesByScale(emote) {
  const by = new Map();
  for (const img of emote.images) {
    const cur = by.get(img.scale);
    if (!cur || rank(img, emote) < rank(cur, emote)) by.set(img.scale, img);
  }
  return new Map([...by.entries()].sort((a, b) => a[0] - b[0]));
}

/** The image closest to `scale`: exact, else the largest below, else the smallest above. */
export function pickImage(emote, scale) {
  const by = imagesByScale(emote);
  if (by.has(scale)) return by.get(scale);
  let below = null;
  let above = null;
  for (const [s, img] of by) {
    if (s < scale) below = img;
    else if (s > scale && !above) above = img;
  }
  return below || above || null;
}
