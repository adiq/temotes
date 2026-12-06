// Mounts Scalar API Reference with both spec versions. Classic script (not a
// module) so it runs right after the pinned Scalar bundle.
(function () {
  var params = new URLSearchParams(location.search);
  var current = params.get('api') === 'v2' ? 'v2' : 'v1';
  var spec = function (v) {
    return new URL('../openapi/' + v + '.yaml', location.href).href;
  };

  // Header: mark the active version and point the YAML link at it.
  document.querySelectorAll('.refbar-versions a').forEach(function (a) {
    if (a.dataset.api === current) a.setAttribute('aria-current', 'page');
  });
  document.getElementById('raw-link').href = '../openapi/' + current + '.yaml';

  if (!window.Scalar || typeof window.Scalar.createApiReference !== 'function') {
    document.getElementById('ref-loading').textContent =
      'The interactive reference could not be loaded (the script CDN may be blocked on this network).';
    return;
  }

  document.getElementById('ref-fallback').hidden = true;
  window.Scalar.createApiReference('#app', {
    sources: [
      { title: 'temotes v1 (stable)', slug: 'v1', url: spec('v1'), default: current === 'v1' },
      { title: 'temotes v2 (preview)', slug: 'v2', url: spec('v2'), default: current === 'v2' },
    ],
    theme: 'default',
    layout: 'modern',
    forceDarkModeState: 'dark',
    hideDarkModeToggle: true,
    withDefaultFonts: false,
    telemetry: false,
    showDeveloperTools: 'never',
    agent: { disabled: true },
    mcp: { disabled: true },
    documentDownloadType: 'both',
    defaultOpenAllTags: true,
    hideClientButton: false,
    metaData: { title: 'API reference – temotes' },
    customCss: [
      '.dark-mode {',
      '  --scalar-background-1: #0e0e10; --scalar-background-2: #18181b; --scalar-background-3: #1f1f23;',
      '  --scalar-background-accent: rgb(145 71 255 / 0.18);',
      '  --scalar-color-1: #efeff1; --scalar-color-2: #adadb8; --scalar-color-3: #8a8a95;',
      '  --scalar-color-accent: #bf94ff; --scalar-border-color: #2f2f35;',
      '  --scalar-button-1: #9147ff; --scalar-button-1-color: #fff; --scalar-button-1-hover: #772ce8;',
      '  --scalar-sidebar-background-1: #0e0e10; --scalar-sidebar-item-active-background: rgb(145 71 255 / 0.18);',
      '  --scalar-sidebar-color-active: #efeff1; --scalar-sidebar-border-color: #2f2f35;',
      '}',
      '.scalar-app, .scalar-api-reference { --scalar-font: "Inter", system-ui, sans-serif;',
      '  --scalar-font-code: ui-monospace, "SFMono-Regular", "JetBrains Mono", Menlo, Consolas, monospace; }',
    ].join('\n'),
  });
})();
