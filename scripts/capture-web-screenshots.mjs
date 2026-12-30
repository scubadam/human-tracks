import { execFileSync, spawn } from 'node:child_process';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const require = createRequire(import.meta.url);
const scriptDir = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(scriptDir, '..');

function parseArgs(argv) {
  let outDir = path.join(repoRoot, 'docs/images/screenshots-raw');
  for (let i = 0; i < argv.length; i += 1) {
    if (argv[i] === '--out-dir' && argv[i + 1]) {
      outDir = path.resolve(argv[i + 1]);
      i += 1;
    }
  }
  return { outDir };
}

function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer();
    server.listen(0, '127.0.0.1', () => {
      const addr = server.address();
      server.close((err) => {
        if (err) reject(err);
        else resolve(addr.port);
      });
    });
    server.on('error', reject);
  });
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function waitFor(label, timeoutMs, fn) {
  const deadline = Date.now() + timeoutMs;
  let lastErr;
  while (Date.now() < deadline) {
    try {
      if (await fn()) return;
    } catch (err) {
      lastErr = err;
    }
    await sleep(150);
  }
  throw new Error(`Timed out waiting for ${label}${lastErr ? `: ${lastErr.message}` : ''}`);
}

async function fetchJSON(url, options = {}) {
  const res = await fetch(url, {
    ...options,
    headers: {
      ...(options.body ? { 'Content-Type': 'application/json' } : {}),
      ...(options.headers || {}),
    },
  });
  if (!res.ok) {
    const text = await res.text();
    throw new Error(`${options.method || 'GET'} ${url} failed: HTTP ${res.status} ${text}`);
  }
  return res.json();
}

function detectChromeBinary() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
  ].filter(Boolean);
  for (const bin of candidates) {
    if (fs.existsSync(bin)) return bin;
  }
  throw new Error(`No Chrome/Chromium binary found (checked: ${candidates.join(', ')})`);
}

async function main() {
  const { outDir } = parseArgs(process.argv.slice(2));
  fs.mkdirSync(outDir, { recursive: true });

  const pwModule = process.env.PLAYWRIGHT_MODULE_DIR || 'playwright-core';
  const { chromium } = require(pwModule);
  const chromeBin = detectChromeBinary();

  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ht-web-shots-'));
  const dataDir = path.join(tmpDir, 'data');
  fs.mkdirSync(dataDir, { recursive: true });
  const mockBin = path.join(tmpDir, 'mock-ecosystem');
  const htBin = path.join(tmpDir, 'human-tracks');
  const cfgPath = path.join(tmpDir, 'config.yaml');

  const procs = [];
  let browser;
  try {
    console.log('Building mock-ecosystem and human-tracks...');
    execFileSync('go', ['build', '-o', mockBin, './cmd/mock-ecosystem'], { cwd: repoRoot, stdio: 'inherit' });
    execFileSync('go', ['build', '-o', htBin, './cmd/human-tracks'], { cwd: repoRoot, stdio: 'inherit' });

    const [mockHttpPort, mockCastPort, mockHaPort, htPort] = await Promise.all([
      freePort(),
      freePort(),
      freePort(),
      freePort(),
    ]);
    const mockHttpUrl = `http://127.0.0.1:${mockHttpPort}`;
    const mockCastAddr = `127.0.0.1:${mockCastPort}`;
    const mockHaUrl = `http://127.0.0.1:${mockHaPort}`;
    const htUrl = `http://127.0.0.1:${htPort}`;
    const haToken = 'mock-ha-session';

    const mockProc = spawn(
      mockBin,
      [
        `--http-addr=127.0.0.1:${mockHttpPort}`,
        `--cast-addr=${mockCastAddr}`,
        `--ha-addr=127.0.0.1:${mockHaPort}`,
        `--ha-token=${haToken}`,
      ],
      { stdio: ['ignore', 'inherit', 'inherit'] },
    );
    procs.push(mockProc);

    await waitFor('mock-ecosystem /healthz', 15000, async () => {
      const res = await fetch(`${mockHttpUrl}/healthz`);
      return res.ok;
    });

    const cfgYAML = `listen: "127.0.0.1:${htPort}"
data_dir: ${JSON.stringify(dataDir)}
policy:
  mode: "conservative"
  default_action: "skip_only"
  min_feed_score: 6
  protect_known_human_homonyms: true
  skip_on_ai_disclosure: true
  collab_policy: "any_blocked"
  max_release_velocity_per_year: 15
  human_cutoff_year: 2023
  skip_dedup_seconds: 15
  max_consecutive_skips: 5
  cooldown_seconds: 60
  disclosure_patterns:
    - "(?i)\\\\b(fully gen ai|ai[- ]generated|made with suno|made with udio|suno ai|udio ai)\\\\b"
feeds:
  - name: "mankidev-mock"
    url: ${JSON.stringify(`${mockHttpUrl}/feeds/mankidev.json`)}
    format: "mankidev_json"
    enabled: true
  - name: "soul-over-ai-mock"
    url: ${JSON.stringify(`${mockHttpUrl}/feeds/soul-over-ai.json`)}
    format: "soul_over_ai_json"
    enabled: true
  - name: "aislist-mock"
    url: ${JSON.stringify(`${mockHttpUrl}/feeds/aislist.txt`)}
    format: "aislist_txt"
    enabled: true
providers:
  musicbrainz:
    enabled: true
    base_url: ${JSON.stringify(mockHttpUrl)}
    timeout_ms: 2500
  ytmusic:
    enabled: true
    base_url: ${JSON.stringify(mockHttpUrl)}
    timeout_ms: 2500
  webhook:
    enabled: true
    url: ${JSON.stringify(`${mockHttpUrl}/webhook/verdict`)}
    timeout_ms: 2000
cast:
  enabled: true
  mdns_enabled: false
  static_devices:
    - ${JSON.stringify(mockCastAddr)}
  only_apps:
    - "YouTube Music"
  poll_interval_seconds: 2
home_assistant:
  enabled: true
  url: ${JSON.stringify(mockHaUrl)}
  token: ${JSON.stringify(haToken)}
  entity_globs:
    - "media_player.*"
  only_apps:
    - "YouTube Music"
privacy:
  keep_history: true
  max_history_entries: 200
  cache_ttl_hours: 24
`;
    fs.writeFileSync(cfgPath, cfgYAML, { mode: 0o600 });

    const htProc = spawn(htBin, ['--config', cfgPath], {
      stdio: ['ignore', 'inherit', 'inherit'],
    });
    procs.push(htProc);

    await waitFor('human-tracks /healthz', 15000, async () => {
      const res = await fetch(`${htUrl}/healthz`);
      return res.ok;
    });
    await waitFor('Cast and HA watchers connected', 15000, async () => {
      const st = await fetchJSON(`${mockHttpUrl}/healthz`);
      return st.cast_clients >= 1 && st.ha_clients >= 1;
    });

    console.log('Seeding deterministic Web UI data...');
    await fetchJSON(`${htUrl}/api/v1/feeds/sync`, { method: 'POST', body: '{}' });
    await fetchJSON(`${htUrl}/api/v1/lists/allow`, {
      method: 'POST',
      body: JSON.stringify({ kind: 'artist', value: 'Radiohead' }),
    });
    await fetchJSON(`${htUrl}/api/v1/lists/block`, {
      method: 'POST',
      body: JSON.stringify({ kind: 'artist', value: 'Prompted Slop' }),
    });
    await fetchJSON(`${htUrl}/api/v1/check`, {
      method: 'POST',
      body: JSON.stringify({ artist: 'Portishead', title: 'Roads', source: 'android_auto', device_name: 'Pixel Phone' }),
    });
    await fetchJSON(`${htUrl}/api/v1/check`, {
      method: 'POST',
      body: JSON.stringify({ artist: 'KATSEYE', title: 'Gabriela', source: 'android_auto', device_name: 'Pixel Phone' }),
    });
    await fetchJSON(`${mockHttpUrl}/mock/cast/play`, {
      method: 'POST',
      body: JSON.stringify({ app: 'YouTube Music', artist: 'Glass Harbor', title: 'Real Indie Track', media_session_id: 101 }),
    });
    await fetchJSON(`${mockHttpUrl}/mock/cast/play`, {
      method: 'POST',
      body: JSON.stringify({ app: 'YouTube Music', artist: 'The Velvet Sundown', title: 'Let it Burn', media_session_id: 102 }),
    });
    await fetchJSON(`${mockHttpUrl}/mock/ha/play`, {
      method: 'POST',
      body: JSON.stringify({
        entity_id: 'media_player.kitchen_speaker',
        friendly_name: 'Kitchen Speaker',
        app_name: 'YouTube Music',
        artist: 'Synthetic Choir',
        title: 'Prompted Anthem',
      }),
    });

    await waitFor('5 seeded history entries', 15000, async () => {
      const h = await fetchJSON(`${htUrl}/api/v1/history?limit=20`);
      return Array.isArray(h.entries) && h.entries.length >= 5;
    });

    console.log(`Launching headless Chrome (${chromeBin})...`);
    browser = await chromium.launch({
      executablePath: chromeBin,
      headless: true,
      args: ['--no-sandbox', '--disable-gpu'],
    });
    const context = await browser.newContext({
      viewport: { width: 1280, height: 900 },
      deviceScaleFactor: 1,
      colorScheme: 'dark',
    });
    const page = await context.newPage();
    await page.goto(htUrl, { waitUntil: 'networkidle' });
    await page.waitForFunction(() => document.getElementById('stat-mode')?.textContent?.trim() === 'conservative');
    await page.waitForFunction(() => document.querySelectorAll('#history-body tr').length >= 5);

    await page.fill('#check-artist', 'The Velvet Sundown');
    await page.click('#check-form button[type="submit"]');
    await page.waitForSelector('#check-result:not(.hidden)');
    await page.waitForFunction(() => document.getElementById('check-result')?.textContent?.includes('SKIP'));

    const darkPath = path.join(outDir, 'web-dashboard-dark.png');
    await page.emulateMedia({ colorScheme: 'dark' });
    await page.waitForTimeout(200);
    await page.screenshot({ path: darkPath, fullPage: true });

    const lightPath = path.join(outDir, 'web-dashboard-light.png');
    await page.emulateMedia({ colorScheme: 'light' });
    await page.waitForTimeout(200);
    await page.screenshot({ path: lightPath, fullPage: true });

    console.log(`Captured ${darkPath} and ${lightPath}`);
  } finally {
    if (browser) await browser.close().catch(() => {});
    for (const p of procs) {
      if (p && !p.killed) {
        p.kill('SIGTERM');
      }
    }
    await sleep(300);
    for (const p of procs) {
      if (p && p.exitCode === null) {
        p.kill('SIGKILL');
      }
    }
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
