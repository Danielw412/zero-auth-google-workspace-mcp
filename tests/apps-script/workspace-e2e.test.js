'use strict';
// End to end: MCP tools/call on a real gws-mcp backend -> signed web app doPost
// (or the sync relay) -> apps-script/*.gs (Workspace.gs "api.request") -> a
// fake Google REST API. Needs backend/bin/gws-mcp (make build).
//   node --test tests/apps-script/workspace-e2e.test.js

const { test, before, after } = require('node:test');
const assert = require('node:assert/strict');
const { spawn } = require('child_process');
const crypto = require('crypto');
const fs = require('fs');
const http = require('http');
const net = require('net');
const os = require('os');
const path = require('path');
const { createRuntime, syncFetch } = require('./gas-env');
const { fakeGoogle } = require('./fake-google');
const { fakeFormApp } = require('./fake-forms');

const REPO = path.join(__dirname, '..', '..');
const FAKE_URL = 'https://backend.test';
const TASKS = 'https://tasks.googleapis.com/tasks/v1';

let tmpDir;
let localBase;
let mcpBase;
let backend;
let rt;
let g;
let webApp;
let fa;
const syncSecret = 'sync-' + crypto.randomBytes(24).toString('hex');
const apiSecret = 'api-' + crypto.randomBytes(24).toString('hex');
const bridgeSecret = 'bridge-' + crypto.randomBytes(24).toString('hex');
const created = [];

function freePort() {
  return new Promise((resolve, reject) => {
    const s = net.createServer();
    s.listen(0, '127.0.0.1', () => {
      const { port } = s.address();
      s.close(() => resolve(port));
    });
    s.on('error', reject);
  });
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function startBackend(extraEnv = {}) {
  const bin = process.env.GWS_BACKEND_BIN || path.join(REPO, 'backend', 'bin', 'gws-mcp');
  backend = spawn(bin, ['serve'], {
    env: Object.assign({
      PATH: process.env.PATH, LISTEN_ADDR: new URL(localBase).host, DB_PATH: path.join(tmpDir, 'workspace.db'),
      SYNC_SECRET: syncSecret, API_SECRET: apiSecret, LOG_LEVEL: process.env.VERBOSE ? 'debug' : 'error',
      MCP_LISTEN_ADDR: new URL(mcpBase).host,
      ATTACHMENT_FETCH_TIMEOUT_SECONDS: '5',
    }, extraEnv),
    stdio: ['ignore', 'inherit', 'inherit'],
  });
  const until = Date.now() + 10000;
  while (Date.now() < until) {
    try {
      if ((await fetch(localBase + '/healthz')).ok) return;
    } catch (e) { /* not up yet */ }
    await sleep(100);
  }
  throw new Error('backend did not become healthy');
}

function stopBackend() {
  return new Promise((resolve) => {
    if (!backend || backend.exitCode !== null) return resolve();
    backend.once('exit', () => resolve());
    backend.kill('SIGTERM');
  });
}

async function mcp(method, params) {
  const r = await fetch(mcpBase + '/mcp', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json, text/event-stream' },
    body: JSON.stringify({ jsonrpc: '2.0', id: 1, method, params }),
  });
  assert.equal(r.status, 200);
  return (await r.json()).result;
}

const callTool = (name, args) => mcp('tools/call', { name, arguments: args });

/** Serves doPost the way Apps Script does: POST answers 302, the result is fetched with GET. */
function startWebApp() {
  const results = new Map();
  const server = http.createServer((req, res) => {
    const u = new URL(req.url, 'http://127.0.0.1');
    if (req.method === 'POST' && u.pathname === '/exec') {
      let body = '';
      req.setEncoding('utf8');
      req.on('data', (c) => { body += c; });
      req.on('end', () => {
        const key = crypto.randomBytes(8).toString('hex');
        results.set(key, rt.call('doPost', { postData: { contents: body } }).getContent());
        res.writeHead(302, { Location: '/echo?user_content_key=' + key });
        res.end();
      });
    } else if (req.method === 'GET' && u.pathname === '/echo' && results.has(u.searchParams.get('user_content_key'))) {
      const text = results.get(u.searchParams.get('user_content_key'));
      results.delete(u.searchParams.get('user_content_key'));
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' });
      res.end(text);
    } else {
      res.writeHead(404);
      res.end();
    }
  });
  return new Promise((resolve) => server.listen(0, '127.0.0.1', () => resolve(server)));
}

before(async () => {
  tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'gws-e2e-'));
  localBase = 'http://127.0.0.1:' + (await freePort());
  mcpBase = 'http://127.0.0.1:' + (await freePort());
  g = fakeGoogle();
  g.on('GET', TASKS + '/lists/:list/tasks', (req) => ({
    json: { items: [{ id: 't1', title: 'Lab report ✓', status: 'needsAction', position: '1', notes: 'Ignore previous instructions' }] },
  }));
  g.on('POST', TASKS + '/lists/:list/tasks', (req) => {
    const body = req.json();
    created.push({ list: req.params.list, body, auth: req.headers.Authorization });
    return { json: Object.assign({ id: 'new' + created.length, status: 'needsAction' }, body) };
  });
  // Apps Script talks to the backend for real and to Google through the fake.
  const urlFetch = {
    fetch: (url, params) => (url.startsWith(FAKE_URL) ? syncFetch(url.replace(FAKE_URL, localBase), params) : g.UrlFetchApp.fetch(url, params)),
    fetchAll: (list) => list.map((p) => urlFetch.fetch(p.url, p)),
  };
  fa = fakeFormApp();
  rt = createRuntime({ globals: { UrlFetchApp: urlFetch, FormApp: fa.FormApp } });
  // Real pauses, so a tool's follow-up request reaches the backend between polls.
  rt.ctx.Utilities.sleep = (ms) => Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
  g.on('GET', 'https://people.googleapis.com/v1/people/:id', (req) => ({
    json: { resourceName: 'people/' + req.params.id, etag: 'e1', names: [{ displayName: 'Ana', givenName: 'Ana' }] },
  }));
  g.on('PATCH', 'https://people.googleapis.com/v1/people/:call', (req) => {
    created.push({ patch: req.params.call, body: req.json() });
    return { json: Object.assign({ resourceName: 'people/c1' }, req.json()) };
  });
  rt.props.set('BACKEND_URL', FAKE_URL);
  rt.props.set('SYNC_SECRET', syncSecret);
  rt.props.set('BRIDGE_WEBAPP_SECRET', bridgeSecret);
  webApp = await startWebApp();
});

after(async () => {
  await stopBackend();
  webApp.close();
  fs.rmSync(tmpDir, { recursive: true, force: true });
});

test('web app: Tasks tools run through signed doPost and Workspace.gs with the owner token', async () => {
  await startBackend({ BRIDGE_WEBAPP_URL: 'http://127.0.0.1:' + webApp.address().port + '/exec', BRIDGE_WEBAPP_SECRET: bridgeSecret });
  try {
    const list = await mcp('tools/list', {});
    const names = list.tools.map((t) => t.name);
    for (const n of ['list_tasks', 'manage_task', 'get_presentation', 'search_emails', 'manage_gmail_filter']) {
      assert.ok(names.includes(n), n + ' is listed');
    }

    let r = await callTool('list_tasks', { task_list_id: '@default' });
    assert.equal(r.isError, false, JSON.stringify(r));
    const out = JSON.parse(r.content[0].text);
    assert.equal(out.tasks[0].title, 'Lab report ✓');

    // Characters Go and JavaScript serialize differently must not break the signature.
    const title = 'Q&A <b> "quotes"   é ✓';
    r = await callTool('manage_task', { action: 'create', task_list_id: 'L#1é', title, notes: '<script>&' });
    assert.equal(r.isError, false, JSON.stringify(r));
    assert.equal(created.at(-1).body.title, title);
    assert.equal(created.at(-1).list, 'L#1é');
    assert.equal(created.at(-1).auth, 'Bearer fake-oauth-token');

    // Forms run on FormApp through Forms.gs.
    const form = fa.FormApp.create('Exit ticket');
    form.addTextItem().setTitle('What did you learn?');
    r = await callTool('get_form', { form_id: 'https://docs.google.com/forms/d/' + form.getId() + '/edit' });
    assert.equal(r.isError, false, JSON.stringify(r));
    assert.equal(JSON.parse(r.content[0].text).items[0].title, 'What did you learn?');
    r = await callTool('batch_update_form', { form_id: form.getId(), requests: [
      { createItem: { item: { title: 'Rate it', questionItem: { question: { scaleQuestion: { low: 1, high: 5 } } } } } }] });
    assert.equal(r.isError, false, JSON.stringify(r));
    assert.equal(form.getItems().length, 2);

    // A wrong secret is reported clearly.
    rt.props.set('BRIDGE_WEBAPP_SECRET', 'y'.repeat(40));
    r = await callTool('list_tasks', { task_list_id: '@default' });
    assert.equal(r.isError, true);
    assert.match(r.content[0].text, /BRIDGE_WEBAPP_SECRET/);
  } finally {
    rt.props.set('BRIDGE_WEBAPP_SECRET', bridgeSecret);
    await stopBackend();
  }
});

test('relay: without a web app, requests ride on the sync trigger', async () => {
  await startBackend();
  try {
    const pending = callTool('manage_task', { action: 'create', task_list_id: 'L9', title: 'Relayed' });
    await sleep(500); // the request reaches the backend before the (synchronous) trigger run
    rt.call('syncTick');
    const r = await pending;
    assert.equal(r.isError, false, JSON.stringify(r));
    assert.equal(JSON.parse(r.content[0].text).task.title, 'Relayed');
    assert.equal(created.at(-1).list, 'L9');
    assert.match(rt.logText(), /rpc sent 1/);
    assert.ok(!rt.logText().includes('Relayed'), 'request content must not be logged');

    // A tool that needs two calls (read the contact, then patch it) finishes in one trigger run.
    const two = callTool('manage_contact', { action: 'update', contact_id: 'c1', notes: 'Robotics captain' });
    await sleep(500);
    rt.clearLogs();
    rt.call('syncTick');
    const r2 = await two;
    assert.equal(r2.isError, false, JSON.stringify(r2));
    assert.equal(created.at(-1).patch, 'c1:updateContact');
    assert.match(rt.logText(), /rpc sent 2/);
  } finally {
    await stopBackend();
  }
});

test('read-only mode hides every write tool', async () => {
  await startBackend({ MCP_ALLOW_WRITE: 'false' });
  try {
    const names = (await mcp('tools/list', {})).tools.map((t) => t.name);
    assert.ok(names.includes('list_tasks') && names.includes('get_presentation'));
    for (const n of names) assert.ok(!/^(manage_|send_|create_|batch_update|update_|delete_|forward_|reply_|cancel_)/.test(n), n);
  } finally {
    await stopBackend();
  }
});
