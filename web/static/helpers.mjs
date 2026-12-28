// Pure helper utilities shared between the browser UI and Node unit tests.

export function escapeHtml(value) {
  return String(value ?? '')
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&#39;');
}

export function verdictBadgeClass(verdict) {
  return String(verdict ?? '').toUpperCase() === 'SKIP' ? 'badge-skip' : 'badge-allow';
}

export function formatRelativeTime(isoString, nowMs = Date.now()) {
  if (!isoString) return 'never';
  const ts = Date.parse(isoString);
  if (Number.isNaN(ts)) return 'unknown';
  const diffSec = Math.max(0, Math.round((nowMs - ts) / 1000));
  if (diffSec < 60) return `${diffSec}s ago`;
  const diffMin = Math.round(diffSec / 60);
  if (diffMin < 60) return `${diffMin}m ago`;
  const diffHr = Math.round(diffMin / 60);
  if (diffHr < 48) return `${diffHr}h ago`;
  return `${Math.round(diffHr / 24)}d ago`;
}

export function normalizeArtistInput(raw) {
  return String(raw ?? '')
    .replace(/\s*-\s*topic\s*$/i, '')
    .replace(/^@/, '')
    .trim();
}

export function formatAuthLabel(user) {
  if (!user) return '';
  return String(user.username || user.email || user.subject || '').trim();
}

export function formatKeyPrefix(prefix) {
  const s = String(prefix ?? '').trim();
  return s ? s : '—';
}
