'use strict';
// Tests for apps-script/Setup.gs (the one-click setup()) and for the
// single-file bundle built by scripts/bundle-apps-script.sh. The backend and
// Google are fakes: no network needed.
//   node --test tests/apps-script/setup-gs.test.js

const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('fs');
const os = require('os');
const path = require('path');
const { spawnSync } = require('child_process');
const { createRuntime } = require('./gas-env');
const { fakeGoogle } = require('./fake-google');

const BACKEND = 'https://mcp.example.org';
const SYNC = 'a'.repeat(64);
const BRIDGE = 'b'.repeat(64);

function fakeBackend(g) {
  const seen = [];
  const auth = (req) => {
    seen.push(req.url);
    return req.headers.Authorization === 'Bearer ' + SYNC;
  };
  g.on('GET', BACKEND + '/healthz', () => ({ json: { ok: true } }));
  g.on('GET', BACKEND + '/v1/sync/ping', (req) => (auth(req)
    ? { json: { ok: true, version: 'test', services: ['gmail', 'drive'], serverTime: 'now' } }
    : { status: 401, json: { error: { code: 'unauthorized', message: 'bad secret' } } }));
  g.on('POST', BACKEND + '/v1/sync/known', (req) => (auth(req) ? { json: { unknown: [] } } : { status: 401, json: {} }));
  return seen;
}

function setup(opts = {}) {
  const g = fakeGoogle();
  const seen = fakeBackend(g);
  const rt = createRuntime(Object.assign({ globals: { UrlFetchApp: g.UrlFetchApp } }, opts));
  return { g, rt, seen };
}

test('setup without values explains where to get them and changes nothing', () => {
  const { rt } = setup();
  assert.throws(() => rt.call('setup'), /gws-mcp-ctl apps-script/);
  assert.equal(rt.triggers.length, 0);
  assert.equal(rt.props.get('BACKEND_URL'), undefined);
});

test('setup stores the SETUP block, checks the backend and Google, and installs one trigger', () => {
  const { rt, seen } = setup();
  rt.ctx.SETUP = { BACKEND_URL: BACKEND + '/', SYNC_SECRET: ' ' + SYNC + ' ', BRIDGE_WEBAPP_SECRET: BRIDGE };
  rt.call('setup');
  assert.equal(rt.props.get('BACKEND_URL'), BACKEND);
  assert.equal(rt.props.get('SYNC_SECRET'), SYNC);
  assert.equal(rt.props.get('BRIDGE_WEBAPP_SECRET'), BRIDGE);
  assert.ok(seen.includes(BACKEND + '/v1/sync/ping'));
  const log = rt.logText();
  assert.match(log, /Backend connectivity OK/);
  assert.match(log, /drive: OK/);
  assert.match(log, /Setup complete/);
  assert.match(log, /gws-mcp-ctl webapp/);
  assert.equal(rt.triggers.length, 1);
  assert.equal(rt.triggers[0].fn, 'syncTick');

  // A later paste of a newer file has an empty block: the stored values stay.
  rt.ctx.SETUP = { BACKEND_URL: '', SYNC_SECRET: '', BRIDGE_WEBAPP_SECRET: '' };
  rt.clearLogs();
  rt.call('setup');
  assert.equal(rt.props.get('SYNC_SECRET'), SYNC);
  assert.equal(rt.triggers.length, 1);
  assert.match(rt.logText(), /Setup complete/);
});

test('setup stops before installing the trigger when the backend rejects the secret', () => {
  const { rt } = setup();
  rt.ctx.SETUP = { BACKEND_URL: BACKEND, SYNC_SECRET: 'c'.repeat(64) };
  assert.throws(() => rt.call('setup'), /401/);
  assert.equal(rt.triggers.length, 0);
});

test('setup rejects a non-https URL and ignores <placeholder> values', () => {
  const { rt } = setup();
  rt.ctx.SETUP = { BACKEND_URL: 'http://mcp.example.org', SYNC_SECRET: SYNC };
  assert.throws(() => rt.call('setup'), /https/);
  const fresh = setup().rt;
  fresh.ctx.SETUP = { BACKEND_URL: '<https://your-hostname>', SYNC_SECRET: SYNC };
  assert.throws(() => fresh.call('setup'), /BACKEND_URL and SYNC_SECRET are not set/);
  assert.equal(fresh.props.get('BACKEND_URL'), undefined);
});

test('single-file bundle contains every module and runs setup', () => {
  const out = fs.mkdtempSync(path.join(os.tmpdir(), 'gws-bundle-'));
  try {
    const script = path.join(__dirname, '..', '..', 'scripts', 'bundle-apps-script.sh');
    const r = spawnSync('bash', [script, out], { encoding: 'utf8' });
    assert.equal(r.status, 0, r.stderr);
    const text = fs.readFileSync(path.join(out, 'gws-mcp.gs'), 'utf8');
    assert.ok(text.indexOf('var SETUP = {') < text.indexOf('==== Core.gs'), 'SETUP block comes first');
    const manifest = JSON.parse(fs.readFileSync(path.join(out, 'appsscript.json'), 'utf8'));
    assert.ok(manifest.oauthScopes.includes('https://mail.google.com/'));

    const { rt } = setup({ dir: out, files: ['gws-mcp.gs'] });
    assert.ok(rt.ctx.GWS.services.gmail, 'Gmail module registered');
    assert.equal(typeof rt.ctx.GWS.rpc['api.request'], 'function', 'Workspace module registered');
    assert.equal(typeof rt.ctx.GWS.rpc['forms.create'], 'function', 'Forms module registered');
    assert.equal(typeof rt.ctx.doPost, 'function');
    rt.ctx.SETUP = { BACKEND_URL: BACKEND, SYNC_SECRET: SYNC };
    rt.call('setup');
    assert.equal(rt.triggers.length, 1);
    assert.match(rt.logText(), /Setup complete/);
  } finally {
    fs.rmSync(out, { recursive: true, force: true });
  }
});
