import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const css = fs.readFileSync(path.join(__dirname, '../src/lib/tokens.css'), 'utf8');

function parseLightDarkTokens(source) {
  const tokens = {};
  const re = /(--[a-z0-9-]+)\s*:\s*light-dark\(\s*(#[0-9a-fA-F]{6})\s*,\s*(#[0-9a-fA-F]{6})\s*\)/g;
  for (const m of source.matchAll(re)) {
    tokens[m[1]] = { light: m[2].toLowerCase(), dark: m[3].toLowerCase() };
  }
  return tokens;
}

function hexToRgb(hex) {
  const n = parseInt(hex.slice(1), 16);
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
}

function relLuminance(hex) {
  const [r, g, b] = hexToRgb(hex).map((v) => {
    const s = v / 255;
    return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrastRatio(hexA, hexB) {
  const l1 = relLuminance(hexA);
  const l2 = relLuminance(hexB);
  return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
}

test('declares canonical @layer cascade order', () => {
  assert.match(
    css,
    /@layer\s+tokens,\s*base,\s*components,\s*layout,\s*pages,\s*overrides;/,
    'tokens.css must declare the 6 canonical cascade layers first'
  );
});

test('avoids global * reset and avoids oklch neutral color-mix', () => {
  assert.doesNotMatch(css, /^\s*\*\s*\{/m, 'must not define a global * reset');
  assert.doesNotMatch(css, /color-mix\(\s*in\s+oklch/i, 'must use color-mix(in oklab, ...)');
});

test('all text and accent tokens satisfy WCAG 2.1 AA contrast (>= 4.5:1) in light and dark', () => {
  const t = parseLightDarkTokens(css);
  for (const mode of ['light', 'dark']) {
    for (const fg of ['--text', '--text-muted']) {
      for (const bg of ['--bg', '--surface']) {
        const ratio = contrastRatio(t[fg][mode], t[bg][mode]);
        assert.ok(
          ratio >= 4.5,
          `${mode}: ${fg} (${t[fg][mode]}) on ${bg} (${t[bg][mode]}) contrast ${ratio.toFixed(2)} < 4.5`
        );
      }
    }

    for (const accent of ['--accent-teal', '--accent-blue', '--accent-violet', '--accent-emerald', '--accent-amber', '--accent-rose']) {
      const ratio = contrastRatio(t[accent][mode], t['--accent-ink'][mode]);
      assert.ok(
        ratio >= 4.5,
        `${mode}: ${accent} (${t[accent][mode]}) vs --accent-ink (${t['--accent-ink'][mode]}) contrast ${ratio.toFixed(2)} < 4.5`
      );
    }

    // UI border contrast >= 3:1 against --surface (WCAG 1.4.11).
    const borderRatio = contrastRatio(t['--border'][mode], t['--surface'][mode]);
    assert.ok(
      borderRatio >= 3.0,
      `${mode}: --border (${t['--border'][mode]}) vs --surface (${t['--surface'][mode]}) contrast ${borderRatio.toFixed(2)} < 3.0`
    );

    // Status text vs status backgrounds >= 4.5:1.
    for (const status of ['ok', 'warn', 'danger', 'info']) {
      const ratio = contrastRatio(t[`--${status}`][mode], t[`--${status}-bg`][mode]);
      assert.ok(
        ratio >= 4.5,
        `${mode}: --${status} on --${status}-bg contrast ${ratio.toFixed(2)} < 4.5`
      );
    }
  }
});
