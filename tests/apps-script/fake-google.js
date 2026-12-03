'use strict';
// A synchronous stand-in for UrlFetchApp that answers Google REST API calls
// from JavaScript handlers, for testing apps-script/Workspace.gs.
//
//   const g = fakeGoogle();
//   g.on('GET', 'https://www.googleapis.com/drive/v3/files/:id', (req) => ({ json: { id: req.params.id } }));
//   const rt = createRuntime({ globals: { UrlFetchApp: g.UrlFetchApp } });
//
// A handler returns {status, json} | {status, text, contentType} | {status, bytes, contentType, filename}.

const { makeBlob, toBuffer } = require('./gas-env');

function fakeGoogle() {
  const routes = [];
  const requests = [];

  function on(method, pattern, handler) {
    const [base, query] = pattern.split('?');
    const names = [];
    const re = new RegExp('^' + base.replace(/[.*+?^${}()|[\]\\]/g, '\\$&').replace(/\\?:([a-zA-Z]+)/g, (m, n) => {
      names.push(n);
      return '([^/?]+)';
    }) + '(?:\\?.*)?$');
    routes.push({ method: method.toUpperCase(), re, names, handler, query });
    return api;
  }

  function respond(out) {
    out = out || {};
    const status = out.status || 200;
    let buf;
    let contentType = out.contentType;
    if (out.json !== undefined) {
      buf = Buffer.from(JSON.stringify(out.json));
      contentType = contentType || 'application/json; charset=UTF-8';
    } else if (out.bytes !== undefined) {
      buf = toBuffer(out.bytes);
      contentType = contentType || 'application/octet-stream';
    } else {
      buf = Buffer.from(String(out.text || ''));
      contentType = contentType || 'text/plain';
    }
    const headers = Object.assign({ 'Content-Type': contentType }, out.headers || {});
    if (out.filename) headers['Content-Disposition'] = 'attachment; filename="' + out.filename + '"';
    return {
      getResponseCode: () => status,
      getContentText: () => buf.toString('utf8'),
      getHeaders: () => headers,
      getBlob: () => makeBlob(buf, contentType),
    };
  }

  function payloadBuffer(payload) {
    if (payload === undefined) return Buffer.alloc(0);
    return toBuffer(payload);
  }

  function fetch(url, params = {}) {
    if (api.failOn && api.failOn(url, params)) throw new Error('Exception: Address unavailable: ' + url);
    const method = String(params.method || 'get').toUpperCase();
    const u = new URL(url);
    const body = payloadBuffer(params.payload);
    const req = {
      url, method, headers: params.headers || {}, contentType: params.contentType || '', followRedirects: params.followRedirects,
      query: Object.fromEntries(u.searchParams), searchParams: u.searchParams, body,
      json: () => JSON.parse(body.toString('utf8')), params: {},
    };
    requests.push(req);
    const plain = u.origin + u.pathname;
    for (const r of routes) {
      if (r.method !== method) continue;
      const m = r.re.exec(plain);
      if (!m) continue;
      r.names.forEach((n, i) => { req.params[n] = decodeURIComponent(m[i + 1]); });
      return respond(r.handler(req));
    }
    return respond({ status: 404, json: { error: { code: 404, message: 'fake: no route for ' + method + ' ' + plain, status: 'NOT_FOUND' } } });
  }

  const api = {
    on,
    requests,
    UrlFetchApp: {
      fetch,
      fetchAll: (list) => list.map((p) => fetch(p.url, p)),
    },
    /** Splits a multipart/related upload body into [metadata JSON, content Buffer]. */
    multipart(req) {
      const m = /boundary=([^;]+)/.exec(req.contentType);
      if (!m) throw new Error('not multipart: ' + req.contentType);
      const b = '--' + m[1];
      const text = req.body.toString('latin1');
      const parts = text.split(b).slice(1, -1).map((p) => p.replace(/^\r\n/, '').replace(/\r\n$/, ''));
      const split = (p) => {
        const i = p.indexOf('\r\n\r\n');
        return { headers: p.slice(0, i), body: Buffer.from(p.slice(i + 4), 'latin1') };
      };
      const meta = split(parts[0]);
      const content = split(parts[1]);
      return { metadata: JSON.parse(meta.body.toString('utf8')), contentHeaders: content.headers, content: content.body };
    },
  };
  return api;
}

module.exports = { fakeGoogle };
