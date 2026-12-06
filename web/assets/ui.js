// Small helpers shared by the landing page and the demo.

let toastTimer = 0;

/** Show a short status message in the page's #toast live region. */
export function toast(message) {
  const el = document.getElementById('toast');
  if (!el) return;
  el.textContent = message;
  el.classList.add('show');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => el.classList.remove('show'), 1800);
}

/** Copy text to the clipboard, with a fallback for non-secure contexts. */
export async function copyText(text, label = 'Copied') {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
    } else {
      const ta = document.createElement('textarea');
      ta.value = text;
      ta.setAttribute('readonly', '');
      ta.style.position = 'fixed';
      ta.style.opacity = '0';
      document.body.append(ta);
      ta.select();
      document.execCommand('copy');
      ta.remove();
    }
    toast(label);
    return true;
  } catch {
    toast('Copy failed. Select the text and copy it manually.');
    return false;
  }
}

/** Replace an emote <img> that failed to load with a text chip of its code. */
export function emoteFallback(img) {
  if (!img || !img.isConnected || img.dataset.fallback) return;
  img.dataset.fallback = '1';
  const chip = document.createElement('span');
  chip.className = 'emote-fallback';
  chip.textContent = img.alt || '?';
  chip.title = `${img.alt || 'Emote'}: image could not be loaded`;
  img.replaceWith(chip);
}

/**
 * Watch a container for broken emote images (error events do not bubble, so
 * listen in the capture phase) and also catch images that failed before the
 * script ran.
 */
export function watchBrokenImages(root, selector = 'img.emote', onBroken = emoteFallback) {
  root.addEventListener(
    'error',
    (ev) => {
      const t = ev.target;
      if (t instanceof HTMLImageElement && t.matches(selector)) onBroken(t);
    },
    true,
  );
  for (const img of root.querySelectorAll(selector)) {
    if (img.complete && img.naturalWidth === 0 && img.getAttribute('src')) onBroken(img);
  }
}

/** Quote a string as a single-quoted POSIX shell argument. */
export function shellQuote(s) {
  return `'${String(s).replace(/'/g, `'\\''`)}'`;
}
