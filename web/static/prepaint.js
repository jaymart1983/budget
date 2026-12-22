/* Pre-paint FOUC prevention script: include synchronously right after <meta name="color-scheme">. */
(function () {
  try {
    var themes = {
      'midnight-emerald': { mode: 'dark', color: '#0b1220' },
      'obsidian-violet': { mode: 'dark', color: '#11111b' },
      'nordic-slate': { mode: 'dark', color: '#162032' },
      'daylight-clean': { mode: 'light', color: '#ffffff' },
      'warm-parchment': { mode: 'light', color: '#fbf8f2' }
    };
    var savedTheme = localStorage.getItem('budget_theme') || 'midnight-emerald';
    if (!Object.prototype.hasOwnProperty.call(themes, savedTheme)) {
      savedTheme = 'midnight-emerald';
    }
    document.documentElement.setAttribute('data-theme', savedTheme);

    var themeMeta = document.querySelector('meta[name="theme-color"]');
    if (themeMeta) {
      themeMeta.setAttribute('content', themes[savedTheme].color);
    }

    var scheme = localStorage.getItem('color-scheme') || themes[savedTheme].mode;
    var meta = document.querySelector('meta[name="color-scheme"]');
    if (meta) {
      meta.content = scheme === 'light' || scheme === 'dark' ? scheme : 'light dark';
    }

    var accent = localStorage.getItem('mwap-accent');
    if (accent && /^(teal|blue|violet|emerald|amber|rose)$/.test(accent)) {
      document.documentElement.dataset.accent = accent;
    }

    var rawMix = Number(localStorage.getItem('mwap-canvas-mix') || '0');
    if (Number.isFinite(rawMix) && rawMix >= 0 && rawMix <= 18) {
      document.documentElement.style.setProperty('--canvas-mix', rawMix + '%');
    }
  } catch (_) {
    /* Storage blocked; CSS defaults to system light/dark cleanly. */
  }
})();
