// Site-wide settings. Change DEFAULT_API_BASE to point the landing page and
// the demo at another temotes instance (users can still override it in the
// demo's settings panel or with ?api=… in the demo URL).
export const DEFAULT_API_BASE = 'https://emotes.adamcy.pl';
export const DEFAULT_VERSION = 'v1'; // 'v1' (stable) or 'v2' (preview)

// Canonical provider order. `v1` is the integer v1 uses in its payloads.
export const PROVIDERS = [
  { id: 'twitch', name: 'Twitch', short: 'TW', v1: 0 },
  { id: '7tv', name: '7TV', short: '7TV', v1: 1 },
  { id: 'bttv', name: 'BetterTTV', short: 'BTTV', v1: 2 },
  { id: 'ffz', name: 'FrankerFaceZ', short: 'FFZ', v1: 3 },
];

export const PROVIDER_BY_ID = Object.fromEntries(PROVIDERS.map((p) => [p.id, p]));
