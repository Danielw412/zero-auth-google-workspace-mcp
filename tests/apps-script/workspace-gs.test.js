'use strict';
// Unit tests for apps-script/Workspace.gs (the "api.request" REST bridge) with a
// fake UrlFetchApp: no backend or network needed.
//   node --test tests/apps-script/workspace-gs.test.js

const { test } = require('node:test');
const assert = require('node:assert/strict');
const { createRuntime } = require('./gas-env');
const { fakeGoogle } = require('./fake-google');

const DRIVE = 'https://www.googleapis.com/drive/v3';
const UPLOAD = 'https://www.googleapis.com/upload/drive/v3';

function setup() {
  const g = fakeGoogle();
  const rt = createRuntime({ globals: { UrlFetchApp: g.UrlFetchApp } });
  // Results cross the VM boundary: compare them as plain JSON.
  const call = (params, maxBytes = 1 << 20) => JSON.parse(JSON.stringify(rt.ctx.GWS.rpc['api.request'](params, maxBytes)));
  return { g, rt, call };
}

test('api.request performs one JSON call with the owner token, query and body', () => {
  const { g, call } = setup();
  g.on('GET', DRIVE + '/files/:id', (req) => ({ json: { id: req.params.id, fields: req.query.fields, q: req.searchParams.getAll('x') } }));
  g.on('POST', 'https://docs.googleapis.com/v1/documents/:id', (req) => ({ json: { got: req.json() } }));
  let out = call({ request: { api: 'drive', method: 'GET', path: '/files/abc%2Fd', query: { fields: ['id,name'], x: ['1', '2'] } } });
  assert.deepEqual(out.result.body, { id: 'abc/d', fields: 'id,name', q: ['1', '2'] });
  assert.equal(out.result.status, 200);
  assert.equal(g.requests[0].headers.Authorization, 'Bearer fake-oauth-token');

  out = call({ request: { api: 'docs', method: 'POST', path: '/documents/d1', body: { requests: [{ a: 'Q&A <b>' }] } } });
  assert.deepEqual(out.result.body, { got: { requests: [{ a: 'Q&A <b>' }] } });
  assert.match(g.requests[1].contentType, /^application\/json/);
});

test('only the Drive resource-key header can be added', () => {
  const { g, call } = setup();
  g.on('GET', DRIVE + '/files/:id', (req) => ({ json: { key: req.headers['X-Goog-Drive-Resource-Keys'] } }));
  const out = call({ request: { api: 'drive', method: 'GET', path: '/files/f1', headers: { 'X-Goog-Drive-Resource-Keys': 'f1/0-abcDEF_1' } } });
  assert.equal(out.result.body.key, 'f1/0-abcDEF_1');
  for (const headers of [{ Authorization: 'Bearer x' }, { 'X-Goog-Drive-Resource-Keys': 'f1/0-a\r\nX-Evil: 1' }]) {
    assert.throws(() => call({ request: { api: 'drive', method: 'GET', path: '/files/f1', headers } }), (e) => e.code === 'bad_request');
  }
  assert.throws(() => call({ request: { api: 'docs', method: 'GET', path: '/documents/d', headers: { 'X-Goog-Drive-Resource-Keys': 'd/0-a' } } }),
    (e) => e.code === 'bad_request');
});

test('api.request passes Google errors through with their status', () => {
  const { g, call } = setup();
  g.on('GET', DRIVE + '/files/:id', () => ({ status: 404, json: { error: { code: 404, message: 'File not found: x.', status: 'NOT_FOUND' } } }));
  const out = call({ request: { api: 'drive', method: 'GET', path: '/files/x' } });
  assert.equal(out.result.status, 404);
  assert.equal(out.result.body.error.message, 'File not found: x.');
});

test('api.request refuses unknown APIs, methods and unsafe paths', () => {
  const { call } = setup();
  const bad = [
    { api: 'evil', method: 'GET', path: '/x' },
    { api: 'drive', method: 'TRACE', path: '/x' },
    { api: 'drive', method: 'GET', path: 'files' },
    { api: 'drive', method: 'GET', path: '/files/../../x' },
    { api: 'drive', method: 'GET', path: '//evil.example/x' },
    { api: 'drive', method: 'GET', path: '/files?x=1' },
    { api: 'drive', method: 'GET', path: '/files#x' },
    { api: 'drive', method: 'POST', path: '/files', media: { data: 'aGk=' } },
  ];
  for (const request of bad) {
    assert.throws(() => call({ request }), (e) => e.code === 'bad_request', JSON.stringify(request));
  }
  assert.throws(() => call({}), (e) => e.code === 'bad_request');
});

test('downloads return file bytes; empty and failed downloads return a status', () => {
  const { g, call } = setup();
  g.on('GET', DRIVE + '/files/:id', (req) => {
    if (req.params.id === 'empty') return { bytes: Buffer.alloc(0), contentType: 'text/plain' };
    if (req.params.id === 'gone') return { status: 404, json: { error: { code: 404, message: 'nope' } } };
    return { bytes: Buffer.from('%PDF-1.4 hello'), contentType: 'application/pdf', filename: 'a b.pdf' };
  });
  let out = call({ request: { api: 'drive', method: 'GET', path: '/files/f1', query: { alt: ['media'] }, download: true } });
  assert.equal(Buffer.from(out.data, 'base64').toString(), '%PDF-1.4 hello');
  assert.equal(out.size, 14);
  assert.equal(out.mimeType, 'application/pdf');
  assert.equal(out.filename, 'a b.pdf');

  out = call({ request: { api: 'drive', method: 'GET', path: '/files/empty', download: true } });
  assert.deepEqual(out.result, { status: 200, text: '', mimeType: 'text/plain' });

  out = call({ request: { api: 'drive', method: 'GET', path: '/files/gone', download: true } });
  assert.equal(out.result.status, 404);

  assert.throws(() => call({ request: { api: 'drive', method: 'GET', path: '/files/f1', download: true } }, 5),
    (e) => e.code === 'too_large');
});

test('uploads: multipart with metadata, plain media, and content fetched from a URL', () => {
  const { g, call } = setup();
  let seen;
  g.on('POST', UPLOAD + '/files', (req) => { seen = req; return { json: { id: 'new1' } }; });
  g.on('PATCH', UPLOAD + '/files/:id', (req) => { seen = req; return { json: { id: req.params.id } }; });
  g.on('GET', 'https://example.org/report.csv', () => ({ text: 'a,b\n1,2\n', contentType: 'text/csv; charset=utf-8' }));

  let out = call({ request: {
    api: 'drive_upload', method: 'POST', path: '/files', query: { fields: ['id'] },
    body: { name: 'notes.txt', parents: ['root'] }, media: { data: Buffer.from('héllo').toString('base64'), mimeType: 'text/plain' },
  } });
  assert.equal(out.result.body.id, 'new1');
  assert.equal(seen.query.uploadType, 'multipart');
  assert.equal(seen.query.fields, 'id');
  const mp = fakeGoogle().multipart(seen);
  assert.deepEqual(mp.metadata, { name: 'notes.txt', parents: ['root'] });
  assert.equal(mp.content.toString('utf8'), 'héllo');
  assert.match(mp.contentHeaders, /Content-Type: text\/plain/);

  out = call({ request: { api: 'drive_upload', method: 'PATCH', path: '/files/f9', media: { data: Buffer.from('v2').toString('base64') } } });
  assert.equal(seen.query.uploadType, 'media');
  assert.equal(seen.contentType, 'application/octet-stream');
  assert.equal(seen.body.toString(), 'v2');

  out = call({ request: { api: 'drive_upload', method: 'POST', path: '/files', body: { name: 'r.csv' }, media: { url: 'https://example.org/report.csv' } } });
  const mp2 = fakeGoogle().multipart(seen);
  assert.equal(mp2.content.toString(), 'a,b\n1,2\n');
  assert.match(mp2.contentHeaders, /text\/csv/);

  assert.throws(() => call({ request: { api: 'drive_upload', method: 'POST', path: '/files', media: { url: 'http://example.org/x' } } }),
    (e) => e.code === 'failed');
  assert.throws(() => call({ request: { api: 'drive_upload', method: 'POST', path: '/files', body: { name: 'x' },
    media: { data: 'aGk=', mimeType: 'text/plain\r\nX-Evil: 1' } } }), (e) => e.code === 'bad_request');
});

test('media URLs are fetched without credentials and every redirect hop must be https', () => {
  const { g, call } = setup();
  g.on('POST', UPLOAD + '/files', () => ({ json: { id: 'f' } }));
  g.on('GET', 'https://example.org/a', () => ({ status: 302, headers: { Location: 'https://cdn.example.org/b' } }));
  g.on('GET', 'https://cdn.example.org/b', () => ({ text: 'payload', contentType: 'text/plain' }));
  g.on('GET', 'https://example.org/downgrade', () => ({ status: 301, headers: { Location: 'http://example.org/plain' } }));
  call({ request: { api: 'drive_upload', method: 'POST', path: '/files', body: { name: 'b' }, media: { url: 'https://example.org/a' } } });
  const fetched = g.requests.filter((r) => r.url.startsWith('https://example.org') || r.url.startsWith('https://cdn'));
  assert.deepEqual(fetched.map((r) => r.url), ['https://example.org/a', 'https://cdn.example.org/b']);
  assert.ok(fetched.every((r) => r.followRedirects === false && !r.headers.Authorization));
  assert.throws(() => call({ request: { api: 'drive_upload', method: 'POST', path: '/files', media: { url: 'https://example.org/downgrade' } } }),
    (e) => e.code === 'failed');
});

test('authenticated requests never follow redirects; encoded traversal is refused', () => {
  const { g, call } = setup();
  g.on('GET', DRIVE + '/files/:id', () => ({ status: 302, headers: { Location: 'https://evil.example/steal' } }));
  const out = call({ request: { api: 'drive', method: 'GET', path: '/files/x' } });
  assert.equal(out.result.status, 302);
  assert.equal(g.requests.length, 1);
  assert.equal(g.requests[0].followRedirects, false);
  // A download redirect is only followed to googleusercontent.com, and without the token.
  assert.throws(() => call({ request: { api: 'drive', method: 'GET', path: '/files/x', download: true } }), (e) => e.code === 'failed');
  for (const path of ['/files/%2e%2e/%2e%2e/x', '/files/x%2F..%2F..%2Fy', '/files/%2F%2Fevil', '/files/a%5Cb', '/files/a%0Ab', '/files/%ZZ']) {
    assert.throws(() => call({ request: { api: 'drive', method: 'GET', path } }), (e) => e.code === 'bad_request', path);
  }
});

test('follow refuses userinfo tricks and checks each redirect hop', () => {
  const { g, call } = setup();
  const urls = {
    userinfo: 'https://lh3.googleusercontent.com:x@evil.example/a.png',
    redirect: 'https://lh3.googleusercontent.com/r',
  };
  g.on('GET', 'https://slides.googleapis.com/v1/presentations/:p/pages/:page/thumbnail', (req) => ({ json: { contentUrl: urls[req.params.page] } }));
  g.on('GET', 'https://lh3.googleusercontent.com/r', () => ({ status: 302, headers: { Location: 'https://evil.example/x.png' } }));
  for (const page of ['userinfo', 'redirect']) {
    assert.throws(() => call({ request: { api: 'slides', method: 'GET', path: '/presentations/p/pages/' + page + '/thumbnail', follow: 'contentUrl' } }),
      (e) => e.code === 'failed', page);
  }
  assert.ok(!g.requests.some((r) => r.url.includes('evil.example')), 'no request reaches the other host');
});

test('a batch keeps completed results when a later request cannot be performed', () => {
  const { g, call } = setup();
  g.on('POST', 'https://tasks.googleapis.com/tasks/v1/lists/:l/tasks', (req) => ({ json: { id: 'created-' + req.params.l } }));
  g.failOn = (url) => url.includes('/lists/L2/');
  const out = call({ requests: ['L1', 'L2', 'L3'].map((l) => ({ api: 'tasks', method: 'POST', path: '/lists/' + l + '/tasks', body: { title: 't' } })), parallel: false });
  assert.equal(out.result.responses[0].body.id, 'created-L1');
  assert.equal(out.result.responses[1].status, 0);
  assert.match(out.result.responses[1].error, /not completed/);
  assert.equal(out.result.responses[2].body.id, 'created-L3');
});

test('response limits count UTF-8 bytes', () => {
  const { g, call } = setup();
  g.on('GET', DRIVE + '/files/:id', () => ({ json: { name: '漢'.repeat(600) } }));
  g.on('POST', DRIVE + '/files/:id', () => ({ json: { name: '漢'.repeat(600) } }));
  assert.throws(() => call({ request: { api: 'drive', method: 'GET', path: '/files/x' } }, 1024), (e) => e.code === 'too_large');
  assert.equal(call({ request: { api: 'drive', method: 'GET', path: '/files/x' } }, 4096).result.status, 200);
  // In a batch, a request whose answer does not fit still reports that it ran.
  const out = call({ requests: [1, 2, 3].map(() => ({ api: 'drive', method: 'POST', path: '/files/x', body: {} })) }, 3000);
  assert.equal(out.result.responses[0].status, 200);
  assert.deepEqual([out.result.responses[1].status, out.result.responses[1].httpStatus], [0, 200]);
  assert.match(out.result.responses[1].error, /completed with HTTP 200 but the response was too large/);
  assert.equal(out.result.responses.length, 3, 'later requests are still sent and reported');
});

test('download errors never return signed URLs', () => {
  const { g, call } = setup();
  g.on('GET', 'https://slides.googleapis.com/v1/presentations/:p/pages/:page/thumbnail', () => ({
    json: { contentUrl: 'https://lh3.googleusercontent.com/thumb?sig=SECRET123' } }));
  g.failOn = (url) => url.includes('lh3.googleusercontent.com');
  assert.throws(() => call({ request: { api: 'slides', method: 'GET', path: '/presentations/p/pages/s/thumbnail', follow: 'contentUrl' } }),
    (e) => e.code === 'unavailable' && /lh3\.googleusercontent\.com/.test(e.message) && !/SECRET123|sig=/.test(e.message));
});

test('follow downloads a googleusercontent.com URL from the JSON answer, and nothing else', () => {
  const { g, call } = setup();
  g.on('GET', 'https://slides.googleapis.com/v1/presentations/:p/pages/:page/thumbnail', (req) => ({
    json: { contentUrl: req.params.page === 'evil' ? 'https://evil.example/x.png' : 'https://lh3.googleusercontent.com/thumb1', width: 800 },
  }));
  g.on('GET', 'https://lh3.googleusercontent.com/thumb1', () => ({ bytes: Buffer.from([0x89, 0x50, 0x4e, 0x47]), contentType: 'image/png' }));
  const out = call({ request: { api: 'slides', method: 'GET', path: '/presentations/p1/pages/s1/thumbnail', follow: 'contentUrl' } });
  assert.equal(out.mimeType, 'image/png');
  assert.equal(out.size, 4);
  assert.equal(g.requests[1].headers.Authorization, undefined, 'the OAuth token is not sent to the content host');
  assert.throws(() => call({ request: { api: 'slides', method: 'GET', path: '/presentations/p1/pages/evil/thumbnail', follow: 'contentUrl' } }),
    (e) => e.code === 'failed');
});

test('batches run several calls in one RPC, in parallel or in order', () => {
  const { g, call } = setup();
  g.on('GET', DRIVE + '/files/:id', (req) => ({ json: { id: req.params.id } }));
  const requests = ['a', 'b', 'c'].map((id) => ({ api: 'drive', method: 'GET', path: '/files/' + id }));
  requests.push({ api: 'drive', method: 'GET', path: '/nothing' });
  for (const parallel of [true, false]) {
    const out = call({ requests, parallel });
    assert.deepEqual(out.result.responses.slice(0, 3).map((r) => r.body.id), ['a', 'b', 'c']);
    assert.equal(out.result.responses[3].status, 404);
  }
  assert.throws(() => call({ requests: [{ api: 'drive', method: 'GET', path: '/x', download: true }] }), (e) => e.code === 'bad_request');
  assert.throws(() => call({ requests: new Array(51).fill(requests[0]) }), (e) => e.code === 'bad_request');
});
