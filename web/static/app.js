import {
  escapeHtml,
  formatAuthLabel,
  formatKeyPrefix,
  formatRelativeTime,
  normalizeArtistInput,
  verdictBadgeClass,
} from './helpers.mjs';

const TOKEN_STORAGE_KEY = 'human_tracks_api_token';

function showError(message) {
  const banner = document.getElementById('error-banner');
  if (!banner) return;
  if (!message) {
    banner.textContent = '';
    banner.classList.add('hidden');
    return;
  }
  banner.textContent = message;
  banner.classList.remove('hidden');
}

function setAuthPromptVisible(visible, info = null) {
  const panel = document.getElementById('auth-panel');
  if (!panel) return;
  panel.classList.toggle('hidden', !visible);
  if (!info) return;

  const oidcBox = document.getElementById('oidc-login-box');
  const oidcLink = document.getElementById('oidc-login-link');
  const tokenDetails = document.getElementById('token-login-details');
  if (info.oidc_enabled) {
    oidcBox.classList.remove('hidden');
    oidcLink.textContent = `Sign in with ${info.oidc_provider_name || 'SSO'}`;
    tokenDetails.open = false;
  } else {
    oidcBox.classList.add('hidden');
    tokenDetails.open = true;
  }
}

function updateAuthChrome(info) {
  const userBadge = document.getElementById('user-badge');
  const userLabel = document.getElementById('user-label');
  const keysPanel = document.getElementById('api-keys-panel');

  if (info.authenticated && info.auth_method === 'oidc' && info.user) {
    userLabel.textContent = formatAuthLabel(info.user);
    userBadge.classList.remove('hidden');
  } else {
    userBadge.classList.add('hidden');
  }
  keysPanel.classList.toggle('hidden', !info.authenticated);
}

function renderAPIKeys(keys) {
  const tbody = document.getElementById('api-keys-body');
  if (!keys || keys.length === 0) {
    tbody.innerHTML = '<tr><td colspan="5" class="muted">No API keys generated yet.</td></tr>';
    return;
  }
  tbody.innerHTML = keys.map((k) => `
    <tr>
      <td>${escapeHtml(k.name)}</td>
      <td><code>${escapeHtml(formatKeyPrefix(k.prefix))}</code></td>
      <td class="muted">${escapeHtml(formatRelativeTime(k.created_at))}</td>
      <td class="muted">${escapeHtml(formatRelativeTime(k.last_used))}</td>
      <td><button class="btn btn-small btn-danger" data-revoke-key="${escapeHtml(k.id)}">Revoke</button></td>
    </tr>
  `).join('');
}

async function fetchAuthInfo() {
  const token = sessionStorage.getItem(TOKEN_STORAGE_KEY) || '';
  const headers = token ? { Authorization: `Bearer ${token}` } : {};
  const res = await fetch('/auth/info', { headers });
  if (!res.ok) {
    return { auth_required: false, authenticated: true, auth_method: 'none', oidc_enabled: false };
  }
  return res.json();
}

async function api(path, options = {}) {
  const token = sessionStorage.getItem(TOKEN_STORAGE_KEY) || '';
  const headers = {
    ...(options.body ? { 'Content-Type': 'application/json' } : {}),
    ...(token ? { Authorization: `Bearer ${token}` } : {}),
    ...(options.headers || {}),
  };
  const res = await fetch(path, { ...options, headers });
  if (res.status === 401) {
    sessionStorage.removeItem(TOKEN_STORAGE_KEY);
    const info = await fetchAuthInfo().catch(() => null);
    setAuthPromptVisible(true, info);
    if (info) updateAuthChrome(info);
    throw new Error('Sign in or enter a valid API key to continue.');
  }
  if (!res.ok) {
    const err = await res.json().catch(() => ({ error: `HTTP ${res.status}` }));
    throw new Error(err.error || `HTTP ${res.status}`);
  }
  setAuthPromptVisible(false);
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
  const info = await fetchAuthInfo();
  updateAuthChrome(info);
  if (info.auth_required && !info.authenticated) {
    setAuthPromptVisible(true, info);
    showError('');
    return;
  }
  setAuthPromptVisible(false, info);

  const [status, lists, history, keysPayload] = await Promise.all([
    api('/api/v1/status'),
    api('/api/v1/lists'),
    api('/api/v1/history?limit=100'),
    api('/api/v1/keys'),
  ]);
  showError('');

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
  renderAPIKeys(keysPayload.keys);
}

async function runAction(fn) {
  try {
    showError('');
    await fn();
  } catch (err) {
    showError(err.message || 'Request failed');
  }
}

document.getElementById('auth-form').addEventListener('submit', (ev) => {
  ev.preventDefault();
  const tok = document.getElementById('auth-token-input').value.trim();
  if (!tok) return;
  sessionStorage.setItem(TOKEN_STORAGE_KEY, tok);
  document.getElementById('auth-token-input').value = '';
  runAction(refreshAll);
});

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

document.getElementById('list-form').addEventListener('submit', (ev) => {
  ev.preventDefault();
  const target = document.getElementById('list-target').value;
  const kind = document.getElementById('list-kind').value;
  const value = document.getElementById('list-value').value.trim();
  runAction(async () => {
    await api(`/api/v1/lists/${target}`, {
      method: 'POST',
      body: JSON.stringify({ kind, value }),
    });
    document.getElementById('list-value').value = '';
    await refreshAll();
  });
});

document.addEventListener('click', (ev) => {
  const rm = ev.target.closest('[data-remove-value]');
  if (rm) {
    runAction(async () => {
      await api(`/api/v1/lists/${rm.dataset.removeTarget}`, {
        method: 'DELETE',
        body: JSON.stringify({ kind: rm.dataset.removeKind, value: rm.dataset.removeValue }),
      });
      await refreshAll();
    });
    return;
  }
  const quick = ev.target.closest('[data-quick-artist]');
  if (quick) {
    runAction(async () => {
      await api(`/api/v1/lists/${quick.dataset.quickTarget}`, {
        method: 'POST',
        body: JSON.stringify({ kind: 'artist', value: quick.dataset.quickArtist }),
      });
      await refreshAll();
    });
    return;
  }
  const revoke = ev.target.closest('[data-revoke-key]');
  if (revoke) {
    runAction(async () => {
      await api(`/api/v1/keys/${encodeURIComponent(revoke.dataset.revokeKey)}`, {
        method: 'DELETE',
      });
      await refreshAll();
    });
  }
});

document.getElementById('logout-btn').addEventListener('click', () => {
  runAction(async () => {
    await fetch('/auth/logout', { method: 'POST' });
    sessionStorage.removeItem(TOKEN_STORAGE_KEY);
    document.getElementById('new-key-banner').classList.add('hidden');
    document.getElementById('new-key-value').textContent = '';
    await refreshAll();
  });
});

document.getElementById('create-key-form').addEventListener('submit', (ev) => {
  ev.preventDefault();
  const input = document.getElementById('new-key-name');
  const name = input.value.trim();
  if (!name) return;
  runAction(async () => {
    const res = await api('/api/v1/keys', {
      method: 'POST',
      body: JSON.stringify({ name }),
    });
    input.value = '';
    document.getElementById('new-key-value').textContent = res.token || '';
    document.getElementById('new-key-banner').classList.remove('hidden');
    await refreshAll();
  });
});

document.getElementById('copy-new-key-btn').addEventListener('click', (ev) => {
  const value = document.getElementById('new-key-value').textContent || '';
  if (!value || !navigator.clipboard) return;
  navigator.clipboard.writeText(value).then(() => {
    ev.target.textContent = 'Copied';
    setTimeout(() => { ev.target.textContent = 'Copy'; }, 1500);
  }).catch(() => {});
});

document.getElementById('policy-form').addEventListener('submit', (ev) => {
  ev.preventDefault();
  runAction(async () => {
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
});

document.getElementById('sync-feeds-btn').addEventListener('click', (ev) => {
  const btn = ev.target;
  runAction(async () => {
    btn.disabled = true;
    btn.textContent = 'Syncing...';
    try {
      await api('/api/v1/feeds/sync', { method: 'POST', body: '{}' });
      await refreshAll();
    } finally {
      btn.disabled = false;
      btn.textContent = 'Sync Feeds';
    }
  });
});

document.getElementById('clear-history-btn').addEventListener('click', () => {
  runAction(async () => {
    await api('/api/v1/history', { method: 'DELETE' });
    await refreshAll();
  });
});

runAction(refreshAll);
