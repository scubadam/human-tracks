import assert from 'node:assert/strict';
import test from 'node:test';
import {
  escapeHtml,
  formatAuthLabel,
  formatKeyPrefix,
  formatRelativeTime,
  normalizeArtistInput,
  verdictBadgeClass,
} from './helpers.mjs';

test('escapeHtml neutralizes script tags and quotes', () => {
  const input = `<img src=x onerror="alert('xss')">&`;
  const out = escapeHtml(input);
  assert.equal(out, '&lt;img src=x onerror=&quot;alert(&#39;xss&#39;)&quot;&gt;&amp;');
});

test('verdictBadgeClass distinguishes SKIP and ALLOW', () => {
  assert.equal(verdictBadgeClass('SKIP'), 'badge-skip');
  assert.equal(verdictBadgeClass('skip'), 'badge-skip');
  assert.equal(verdictBadgeClass('ALLOW'), 'badge-allow');
  assert.equal(verdictBadgeClass(''), 'badge-allow');
});

test('formatRelativeTime formats seconds, minutes, hours, days, and empty', () => {
  const base = Date.parse('2026-12-27T12:00:00Z');
  assert.equal(formatRelativeTime('', base), 'never');
  assert.equal(formatRelativeTime('invalid', base), 'unknown');
  assert.equal(formatRelativeTime('2026-12-27T11:59:30Z', base), '30s ago');
  assert.equal(formatRelativeTime('2026-12-27T11:55:00Z', base), '5m ago');
  assert.equal(formatRelativeTime('2026-12-27T09:00:00Z', base), '3h ago');
  assert.equal(formatRelativeTime('2026-12-24T12:00:00Z', base), '3d ago');
});

test('normalizeArtistInput strips YouTube Topic suffix and leading @', () => {
  assert.equal(normalizeArtistInput('Some Band - Topic'), 'Some Band');
  assert.equal(normalizeArtistInput('@synthetic_farm'), 'synthetic_farm');
  assert.equal(normalizeArtistInput('  Real Artist  '), 'Real Artist');
});

test('formatAuthLabel and formatKeyPrefix handle empty and populated values', () => {
  assert.equal(formatAuthLabel(null), '');
  assert.equal(formatAuthLabel({ username: 'listener', email: 'a@example.test' }), 'listener');
  assert.equal(formatAuthLabel({ email: 'a@example.test' }), 'a@example.test');
  assert.equal(formatKeyPrefix('htk_abcd1234...'), 'htk_abcd1234...');
  assert.equal(formatKeyPrefix(''), '—');
});
