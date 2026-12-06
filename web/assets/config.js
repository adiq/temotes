// Site-wide settings. Change DEFAULT_API_BASE to point the landing page and
// the demo at another temotes instance (users can still override it in the
// demo's settings panel or with ?api=… in the demo URL).
export const DEFAULT_API_BASE = 'https://emotes.adamcy.pl';
export const DEFAULT_VERSION = 'v2'; // 'v2' or 'v1' (deprecated)

// Canonical provider order. `v1` is the integer v1 uses in its payloads;
// experimental providers exist in v2 only.
export const PROVIDERS = [
  { id: 'twitch', name: 'Twitch', short: 'TW', v1: 0 },
  { id: '7tv', name: '7TV', short: '7TV', v1: 1 },
  { id: 'bttv', name: 'BetterTTV', short: 'BTTV', v1: 2 },
  { id: 'ffz', name: 'FrankerFaceZ', short: 'FFZ', v1: 3 },
  { id: 'kick', name: 'Kick', short: 'KICK', experimental: true },
];

export const PROVIDER_BY_ID = Object.fromEntries(PROVIDERS.map((p) => [p.id, p]));

// Platforms of the v2 channel routes, with the providers that can have
// emotes for their channels. Kick is experimental (an undocumented Kick
// endpoint) and v2 only.
export const PLATFORMS = [
  { id: 'twitch', name: 'Twitch', host: 'twitch.tv/', providers: ['twitch', '7tv', 'bttv', 'ffz'], login: /^[A-Za-z0-9_]{1,25}$/ },
  { id: 'kick', name: 'Kick', host: 'kick.com/', providers: ['kick', '7tv'], login: /^[A-Za-z0-9_-]{1,40}$/, experimental: true },
];

export const PLATFORM_BY_ID = Object.fromEntries(PLATFORMS.map((p) => [p.id, p]));
