import { spawn } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { chromium } from 'playwright-core';

const ROOT = path.resolve(import.meta.dirname, '..', '..');
const BIN = path.join(ROOT, 'bin', process.platform === 'win32' ? 'havnbyte.exe' : 'havnbyte');
const SCREENSHOT_DIR = path.join(ROOT, 'docs', 'screenshots');
const MGMT_PORT = 18080;
const S3_PORT = 19000;
const BASE_URL = `http://127.0.0.1:${MGMT_PORT}`;

function findBrowserExecutable() {
  const candidates = [
    process.env.CHROME_PATH,
    'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe',
    'C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe',
    'C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe',
    '/usr/bin/google-chrome',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
  ].filter(Boolean);
  for (const p of candidates) {
    if (fs.existsSync(p)) return p;
  }
  return null;
}

async function waitForHealth(url, timeoutMs = 15000) {
  const start = Date.now();
  while (Date.now() - start < timeoutMs) {
    try {
      const res = await fetch(`${url}/healthz`);
      if (res.ok) return;
    } catch {
      // retry
    }
    await new Promise((r) => setTimeout(r, 150));
  }
  throw new Error(`Timed out waiting for ${url}/healthz`);
}

async function main() {
  if (!fs.existsSync(BIN)) {
    throw new Error(`Binary not found at ${BIN}. Run scripts/check.ps1 or make build first.`);
  }
  const executablePath = findBrowserExecutable();
  if (!executablePath) {
    console.log('SKIP: No system Chrome/Chromium/Edge binary found.');
    return;
  }

  fs.mkdirSync(SCREENSHOT_DIR, { recursive: true });
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'havnbyte-e2e-'));
  const dataDir = path.join(tmpDir, 'data');
  const cacheDir = path.join(tmpDir, 'cache');

  const proc = spawn(
    BIN,
    [
      'serve',
      '--data-dir', dataDir,
      '--cache-dir', cacheDir,
      '--mgmt-addr', `127.0.0.1:${MGMT_PORT}`,
      '--s3-addr', `127.0.0.1:${S3_PORT}`,
    ],
    { stdio: ['ignore', 'pipe', 'pipe'] },
  );

  let serverLogs = '';
  proc.stdout.on('data', (d) => { serverLogs += d.toString(); });
  proc.stderr.on('data', (d) => { serverLogs += d.toString(); });

  let browser;
  const consoleErrors = [];
  const pageErrors = [];
  const serverErrors = [];

  try {
    await waitForHealth(BASE_URL);
    const claimToken = fs.readFileSync(path.join(dataDir, 'claim.token'), 'utf8').trim();
    if (!claimToken) throw new Error('Empty claim.token');

    browser = await chromium.launch({
      executablePath,
      headless: true,
      args: ['--no-sandbox', '--disable-dev-shm-usage'],
    });

    const context = await browser.newContext({
      viewport: { width: 1440, height: 900 },
      colorScheme: 'dark',
      reducedMotion: 'reduce',
    });
    const page = await context.newPage();

    page.on('console', (msg) => {
      if (msg.type() === 'error') {
        const text = msg.text();
        // Ignore expected 401 from /api/auth/me or failed-login negative test.
        if (!text.includes('401') && !text.includes('status of 401')) {
          consoleErrors.push(text);
        }
      }
    });
    page.on('pageerror', (err) => pageErrors.push(String(err)));
    page.on('response', (res) => {
      if (res.status() >= 500) {
        serverErrors.push(`${res.status()} ${res.url()}`);
      }
    });

    // 1. Setup Wizard (claim -> create bucket -> create key -> open dashboard)
    await page.goto(BASE_URL, { waitUntil: 'networkidle' });
    await page.getByRole('heading', { name: 'Set up Havnbyte', exact: true }).waitFor();
    await page.locator('#claim-token').fill(claimToken);
    await page.locator('#claim-user').fill('owner');
    await page.locator('#claim-pass').fill('disposable-test-pass-123');
    await page.getByRole('button', { name: 'Claim instance & continue' }).click();

    await page.locator('#wiz-bucket').waitFor();
    await page.locator('#wiz-bucket').fill('amp');
    await page.getByRole('button', { name: 'Create bucket' }).click();

    await page.locator('#wiz-keyname').waitFor();
    await page.locator('#wiz-keyname').fill('amp-backups');
    await page.getByRole('button', { name: 'Generate access key' }).click();

    await page.getByText('shown once', { exact: false }).waitFor();
    await page.getByRole('button', { name: 'Open dashboard' }).click();

    // 2. Wait for Overview & capture desktop dark screenshot
    try {
      await page.getByRole('heading', { name: 'Overview', exact: true }).waitFor({ timeout: 10000 });
    } catch (e) {
      const bodyText = await page.evaluate(() => document.body.innerText);
      throw new Error(`Overview did not appear. URL=${page.url()} console=${JSON.stringify(consoleErrors)} page=${JSON.stringify(pageErrors)} body=${bodyText.slice(0, 500)}\n${e.message}`);
    }
    await page.waitForTimeout(400);
    await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'overview-dark.png'), fullPage: false });

    // 3. Test sign out -> failed login error -> valid login
    await page.getByRole('button', { name: 'Sign out' }).click();
    await page.getByRole('heading', { name: 'Havnbyte', exact: true }).waitFor();
    await page.locator('#login-username').fill('owner');
    await page.locator('#login-password').fill('wrong-password-test');
    await page.getByRole('button', { name: 'Sign in' }).click();
    await page.getByRole('alert').waitFor();
    await page.locator('#login-password').fill('disposable-test-pass-123');
    await page.getByRole('button', { name: 'Sign in' }).click();
    await page.getByRole('heading', { name: 'Overview', exact: true }).waitFor();

    // 4. Desktop routes + keyboard '/' focus check on /files + buckets screenshot
    await page.goto(`${BASE_URL}/buckets`, { waitUntil: 'networkidle' });
    await page.getByRole('heading', { name: 'Buckets', exact: true }).waitFor();
    await page.getByText('amp', { exact: true }).waitFor();
    await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'buckets-dark.png'), fullPage: false });

    await page.goto(`${BASE_URL}/files`, { waitUntil: 'networkidle' });
    await page.getByRole('heading', { name: 'Files', exact: true }).waitFor();
    await page.keyboard.press('/');
    const focusedLabel = await page.evaluate(() => document.activeElement?.getAttribute('aria-label'));
    if (focusedLabel !== 'Search files') {
      throw new Error(`Expected '/' shortcut to focus Search files input, got ${focusedLabel}`);
    }

    for (const route of ['/transfers', '/keys', '/activity', '/settings']) {
      await page.goto(`${BASE_URL}${route}`, { waitUntil: 'networkidle' });
      await page.waitForTimeout(200);
    }

    // 5. Switch to Light theme and capture desktop light Overview
    await page.goto(BASE_URL, { waitUntil: 'networkidle' });
    await page.getByRole('button', { name: 'Switch to light theme' }).click();
    await page.waitForTimeout(300);
    await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'overview-light.png'), fullPage: false });

    // 6. Mobile 360x800 Light theme overflow check across every route + screenshot
    await page.setViewportSize({ width: 360, height: 800 });
    for (const route of ['/', '/buckets', '/files', '/transfers', '/keys', '/activity', '/settings']) {
      await page.goto(`${BASE_URL}${route}`, { waitUntil: 'networkidle' });
      await page.waitForTimeout(200);
      const dims = await page.evaluate(() => ({
        scrollWidth: document.documentElement.scrollWidth,
        innerWidth: window.innerWidth,
      }));
      if (dims.scrollWidth > dims.innerWidth) {
        throw new Error(`Horizontal overflow at 360px on ${route}: scrollWidth=${dims.scrollWidth} > innerWidth=${dims.innerWidth}`);
      }
      if (route === '/') {
        await page.screenshot({ path: path.join(SCREENSHOT_DIR, 'mobile-overview-light.png'), fullPage: false });
      }
    }

    // 7. A LAN IP callback warns before authorization and still fits at 360px (page is on /settings).
    await page.locator('#g-redir').fill('http://192.168.1.50:8080/api/auth/google/callback');
    await page.getByText('Google will not accept this callback.', { exact: false }).waitFor();
    if (await page.getByRole('button', { name: 'Authorize Google Drive' }).isEnabled()) {
      throw new Error('Authorize Google Drive must be disabled for a LAN IP callback');
    }
    const guideWidth = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    if (guideWidth > 0) throw new Error(`Callback guidance overflows by ${guideWidth}px at 360px`);
    await page.getByRole('button', { name: 'Use localhost callback' }).click();
    await page.getByTestId('google-callback').waitFor();

    if (consoleErrors.length > 0 || pageErrors.length > 0 || serverErrors.length > 0) {
      throw new Error(
        `Browser errors detected:\nconsole=${JSON.stringify(consoleErrors)}\npage=${JSON.stringify(pageErrors)}\nhttp5xx=${JSON.stringify(serverErrors)}`,
      );
    }
    console.log('PASS: All local Chromium E2E checks passed (desktop 1440x900 + mobile 360x800, dark + light, reduced motion, zero overflow, zero errors).');
  } finally {
    if (browser) await browser.close();
    proc.kill('SIGTERM');
    await new Promise((r) => setTimeout(r, 300));
    try { fs.rmSync(tmpDir, { recursive: true, force: true }); } catch { /* ignore */ }
    if (consoleErrors.length || pageErrors.length || serverErrors.length) {
      console.error('Server logs:\n', serverLogs);
    }
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
