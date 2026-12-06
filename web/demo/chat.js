// Chat rendering rules, kept free of DOM code.
//
// Precedence on name clashes (later wins): global emotes lose to channel
// emotes; within a scope, providers later in the requested order win.

export function precedence(emote, providerOrder) {
  const p = providerOrder.indexOf(emote.provider);
  return (emote.scope === 'channel' ? 100 : 0) + (p < 0 ? 50 : p);
}

/**
 * Build code -> { emote, shadows } where `emote` is the winner and `shadows`
 * lists the emotes it hides, strongest first.
 */
export function buildIndex(emotes, providerOrder) {
  const sorted = emotes
    .map((e, i) => [precedence(e, providerOrder), i, e])
    .sort((a, b) => a[0] - b[0] || a[1] - b[1])
    .map((x) => x[2]);
  const index = new Map();
  for (const e of sorted) {
    const prev = index.get(e.code);
    index.set(e.code, { emote: e, shadows: prev ? [prev.emote, ...prev.shadows] : [] });
  }
  return index;
}

/** Keys of every emote hidden by another one with the same code. */
export function shadowedKeys(index) {
  const out = new Map();
  for (const { emote, shadows } of index.values()) {
    for (const s of shadows) out.set(s.key, emote);
  }
  return out;
}

/**
 * Split a message like chat does: on whitespace, matching whole words
 * exactly (case-sensitive, punctuation stays part of the word).
 * Returns tokens: { type: 'text'|'space'|'emote', text, hit?, overlays? }.
 * A zero-width emote is attached to the preceding emote as an overlay.
 */
export function tokenize(message, index) {
  const out = [];
  for (const part of String(message).split(/(\s+)/)) {
    if (!part) continue;
    if (/^\s+$/.test(part)) {
      out.push({ type: 'space', text: ' ' });
      continue;
    }
    const hit = index.get(part);
    if (!hit) {
      out.push({ type: 'text', text: part });
      continue;
    }
    if (hit.emote.zeroWidth) {
      let j = out.length - 1;
      while (j >= 0 && out[j].type === 'space') j--;
      if (j >= 0 && out[j].type === 'emote') {
        out.length = j + 1; // drop the space between base and overlay
        out[j].overlays.push({ text: part, hit });
        continue;
      }
    }
    out.push({ type: 'emote', text: part, hit, overlays: [] });
  }
  return out;
}
