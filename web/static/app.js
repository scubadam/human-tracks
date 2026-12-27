import {
  escapeHtml,
  formatRelativeTime,
  normalizeArtistInput,
  verdictBadgeClass,
} from './helpers.mjs';

async function api(path, options = {}) {
  const res = await fetch(path, {
    headers: { 'Content-Type': 'application/json', ...(options.headers || {}) },
    ...options,
  });
  if (!res.ok) {
    const err = await res.json().catch(() => ({ error: `HTTP ${res.status}` }));
    throw new Error(err.error || `HTTP ${res.status}`);
  }
  return res.json();
}

function renderLists(lists) {
  const renderCol = (elId, target, groups) => {
    const ul = document.getElementById(elId);
    const items = [];
    for (const [kind, values] of Object.entries(groups)) {
      for (const value of values || []) {
        items.push({ kind, value });
      }
    }
    if (items.length === 0) {
      ul.innerHTML = '<li class="muted">None configured</li>';
      return;
    }
    ul.innerHTML = items.map(({ kind, value }) => `
      <li class="chip-item">
        <span>${escapeHtml(value)} <small class="muted">(${escapeHtml(kind)})</small></span>
        <button class="btn btn-small" data-remove-target="${escapeHtml(target)}" data-remove-kind="${escapeHtml(kind)}" data-remove-value="${escapeHtml(value)}">Remove</button>
      </li>
    `).join('');
  };

  renderCol('allow-list', 'allow', {
    artist: lists.allow_artists,
    channel_id: lists.allow_channel_ids,
    pattern: lists.allow_patterns,
  });
  renderCol('block-list', 'block', {
    artist: lists.block_artists,
    channel_id: lists.block_channel_ids,
    pattern: lists.block_patterns,
  });
}

function renderHistory(entries) {
  const tbody = document.getElementById('history-body');
  if (!entries || entries.length === 0) {
    tbody.innerHTML = '<tr><td colspan="6" class="muted">No tracks checked yet.</td></tr>';
    return;
  }
  tbody.innerHTML = entries.map((e) => {
    const badge = verdictBadgeClass(e.verdict);
    const label = e.title ? `${e.artist} — ${e.title}` : e.artist;
    return `
      <tr>
        <td class="muted">${escapeHtml(formatRelativeTime(e.timestamp))}</td>
        <td>${escapeHtml(e.device_name || e.source || 'api')}</td>
        <td>${escapeHtml(label)}</td>
        <td><span class="badge ${badge}">${escapeHtml(e.verdict)}</span></td>
        <td><code>${escapeHtml(e.matched_rule)}</code></td>
        <td>
          <button class="btn btn-small" data-quick-target="allow" data-quick-artist="${escapeHtml(e.artist)}">Allow</button>
          <button class="btn btn-small btn-danger" data-quick-target="block" data-quick-artist="${escapeHtml(e.artist)}">Block</button>
        </td>
      </tr>
    `;
  }).join('');
}

async function refreshAll() {
  const [status, lists, history] = await Promise.all([
    api('/api/v1/status'),
    api('/api/v1/lists'),
    api('/api/v1/history?limit=100'),
  ]);

  document.getElementById('stat-mode').textContent = status.policy.mode;
  document.getElementById('stat-artists').textContent = String(status.feed_artists || 0);
  document.getElementById('stat-channels').textContent = String(status.feed_channels || 0);
  const castCount = (status.cast_devices || []).length;
  const haState = status.home_assistant?.connected ? 'HA on' : 'HA off';
  document.getElementById('stat-watchers').textContent = `${castCount} Cast / ${haState}`;

  document.getElementById('pol-mode').value = status.policy.mode;
  document.getElementById('pol-action').value = status.policy.default_action;
  document.getElementById('pol-score').value = String(status.policy.min_feed_score);
  document.getElementById('pol-homonyms').checked = Boolean(status.policy.protect_known_human_homonyms);
  document.getElementById('pol-disclosure').checked = Boolean(status.policy.skip_on_ai_disclosure);

  renderLists(lists);
  renderHistory(history.entries);
}

document.getElementById('check-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const artist = normalizeArtistInput(document.getElementById('check-artist').value);
  const title = document.getElementById('check-title').value.trim();
  const channel_id = document.getElementById('check-channel').value.trim();
  const box = document.getElementById('check-result');
  try {
    const res = await api('/api/v1/check', {
      method: 'POST',
      body: JSON.stringify({ artist, title, channel_id, source: 'webui' }),
    });
    box.classList.remove('hidden');
    const reasons = (res.reasons || []).map((r) => `<li>${escapeHtml(r)}</li>`).join('');
    box.innerHTML = `
      <div>
        <span class="badge ${verdictBadgeClass(res.verdict)}">${escapeHtml(res.verdict)}</span>
        <strong>${escapeHtml(res.artist)}</strong>
        <span class="muted">rule: <code>${escapeHtml(res.matched_rule)}</code> · action: <code>${escapeHtml(res.action)}</code></span>
      </div>
      <ul>${reasons}</ul>
    `;
    await refreshAll();
  } catch (err) {
    box.classList.remove('hidden');
    box.textContent = `Error: ${err.message}`;
  }
});

document.getElementById('list-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const target = document.getElementById('list-target').value;
  const kind = document.getElementById('list-kind').value;
  const value = document.getElementById('list-value').value.trim();
  await api(`/api/v1/lists/${target}`, {
    method: 'POST',
    body: JSON.stringify({ kind, value }),
  });
  document.getElementById('list-value').value = '';
  await refreshAll();
});

document.addEventListener('click', async (ev) => {
  const rm = ev.target.closest('[data-remove-value]');
  if (rm) {
    await api(`/api/v1/lists/${rm.dataset.removeTarget}`, {
      method: 'DELETE',
      body: JSON.stringify({ kind: rm.dataset.removeKind, value: rm.dataset.removeValue }),
    });
    await refreshAll();
    return;
  }
  const quick = ev.target.closest('[data-quick-artist]');
  if (quick) {
    await api(`/api/v1/lists/${quick.dataset.quickTarget}`, {
      method: 'POST',
      body: JSON.stringify({ kind: 'artist', value: quick.dataset.quickArtist }),
    });
    await refreshAll();
  }
});

document.getElementById('policy-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const current = await api('/api/v1/policy');
  current.mode = document.getElementById('pol-mode').value;
  current.default_action = document.getElementById('pol-action').value;
  current.min_feed_score = Number(document.getElementById('pol-score').value) || 6;
  current.protect_known_human_homonyms = document.getElementById('pol-homonyms').checked;
  current.skip_on_ai_disclosure = document.getElementById('pol-disclosure').checked;
  await api('/api/v1/policy', { method: 'PUT', body: JSON.stringify(current) });
  document.getElementById('policy-status').textContent = 'Saved';
  await refreshAll();
});

document.getElementById('sync-feeds-btn').addEventListener('click', async (ev) => {
  ev.target.disabled = true;
  ev.target.textContent = 'Syncing...';
  try {
    await api('/api/v1/feeds/sync', { method: 'POST' });
    await refreshAll();
  } finally {
    ev.target.disabled = false;
    ev.target.textContent = 'Sync Feeds';
  }
});

document.getElementById('clear-history-btn').addEventListener('click', async () => {
  await api('/api/v1/history', { method: 'DELETE' });
  await refreshAll();
});

refreshAll().catch((err) => {
  document.getElementById('stat-mode').textContent = err.message;
});
