/**
 * Zero-Auth Google Workspace MCP — Google Workspace REST bridge.
 *
 * Registers the "api.request" RPC method: the backend sends a description of a
 * Google REST API call (Drive, Docs, Sheets, Slides, Calendar, Tasks, People,
 * Gmail settings) and this module performs it with UrlFetchApp and the script
 * owner's own OAuth token (ScriptApp.getOAuthToken()). The server never sees a
 * Google credential.
 *
 * Only the API base URLs in WS_APIS can be reached, paths are checked (also
 * after percent-decoding), authenticated requests never follow redirects, and
 * the token is never sent anywhere else. The request is always signed by the
 * backend (web app) or delivered over the SYNC_SECRET channel (relay). The
 * OAuth scopes the token carries are the ones listed in appsscript.json; the
 * advanced services listed there make Apps Script enable each REST API in the
 * script's default Google Cloud project.
 *
 * Request params:
 *   { request: {api, method, path, query, body, media, download, follow} }
 *   { requests: [ ...up to 50 requests... ], parallel: true|false }
 * Result: { status, body | text, mimeType }   (download/follow: file bytes)
 *         { responses: [ {status, body | text, mimeType} | {status: 0, error}, ... ] }
 */

var GWS = (typeof GWS !== 'undefined' && GWS) || {
  services: {},
  actions: {},
  rpc: {},
  defaults: {}
};

var WS_APIS = {
  drive: 'https://www.googleapis.com/drive/v3',
  drive_upload: 'https://www.googleapis.com/upload/drive/v3',
  docs: 'https://docs.googleapis.com/v1',
  sheets: 'https://sheets.googleapis.com/v4',
  slides: 'https://slides.googleapis.com/v1',
  calendar: 'https://www.googleapis.com/calendar/v3',
  tasks: 'https://tasks.googleapis.com/tasks/v1',
  people: 'https://people.googleapis.com/v1',
  gmail: 'https://gmail.googleapis.com/gmail/v1/users/me',
  forms: 'https://forms.googleapis.com/v1'
};

var WS_METHODS = { GET: true, POST: true, PUT: true, PATCH: true, DELETE: true };
var WS_PATH_RE = /^\/[A-Za-z0-9\-._~%!$&'()*+,;=:@\/]*$/;
var WS_MAX_BATCH = 50;
var WS_PARALLEL_GROUP = 10;
var WS_MAX_UPLOAD_BYTES = 49 * 1024 * 1024; // UrlFetchApp's request limit is 50 MB, multipart framing included
var WS_MAX_REDIRECTS = 3;
var WS_CONTENT_HOST_RE = /(^|\.)googleusercontent\.com$/;
var WS_RESOURCE_KEYS_RE = /^[A-Za-z0-9_\-]{1,256}\/[A-Za-z0-9_\-]{1,256}(,[A-Za-z0-9_\-]{1,256}\/[A-Za-z0-9_\-]{1,256}){0,49}$/;
var WS_MIME_RE = /^[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,126}\/[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,126}$/;

GWS.services.workspace = GWS.services.workspace || {
  statusLines: function () {
    return ['workspace: REST bridge for ' + Object.keys(WS_APIS).join(', ')];
  }
};

GWS.rpc['api.request'] = function (params, maxBytes) {
  var token = ScriptApp.getOAuthToken();
  if (params && params.requests) {
    return { result: wsBatch_(params.requests, !!params.parallel, maxBytes, token) };
  }
  if (!params || !params.request) throw new BridgeError('bad_request', 'request or requests is required');
  var req = params.request;
  var spec = wsBuild_(req, token);
  if (req.media) wsAttachMedia_(spec, req);
  var resp = wsFetch_(spec);
  var code = resp.getResponseCode();
  if (req.download && code >= 300 && code < 400) {
    // Some downloads are served from a signed googleusercontent.com URL;
    // follow it without the OAuth token.
    var loc = wsHeader_(resp, 'Location');
    if (!WS_CONTENT_HOST_RE.test(wsHost_(loc))) throw new BridgeError('failed', 'unexpected redirect for the download');
    resp = wsFetchPublic_(loc, true);
    code = resp.getResponseCode();
  }
  if ((req.download || req.follow) && wsOK_(code)) {
    if (req.follow) return wsFollow_(resp, req.follow, maxBytes);
    return wsBytesResult_(resp, maxBytes);
  }
  return { result: wsResponse_(resp, maxBytes) };
};

/** Turns a request description into UrlFetchApp params (with url). */
function wsBuild_(req, token) {
  if (!req || typeof req !== 'object') throw new BridgeError('bad_request', 'invalid request');
  var base = WS_APIS[req.api];
  if (!base) throw new BridgeError('bad_request', 'unknown api ' + String(req.api));
  var method = String(req.method || '').toUpperCase();
  if (!WS_METHODS[method]) throw new BridgeError('bad_request', 'unsupported HTTP method ' + method);
  var path = String(req.path || '');
  if (!wsSafePath_(path)) throw new BridgeError('bad_request', 'invalid path');
  var url = base + path;
  var qs = wsQuery_(req.query);
  if (qs) url += '?' + qs;
  var spec = {
    url: url,
    method: method.toLowerCase(),
    muteHttpExceptions: true,
    followRedirects: false, // never hand the bearer token to a redirect target
    headers: { Authorization: 'Bearer ' + token }
  };
  if (req.body !== undefined && req.body !== null && !req.media) {
    spec.contentType = 'application/json; charset=utf-8';
    spec.payload = JSON.stringify(req.body);
  }
  if (req.headers) {
    Object.keys(req.headers).forEach(function (name) {
      var value = String(req.headers[name]);
      if (name.toLowerCase() !== 'x-goog-drive-resource-keys' || !WS_RESOURCE_KEYS_RE.test(value) ||
          (req.api !== 'drive' && req.api !== 'drive_upload')) {
        throw new BridgeError('bad_request', 'header ' + name + ' is not allowed');
      }
      spec.headers['X-Goog-Drive-Resource-Keys'] = value;
    });
  }
  return spec;
}

/** A path below the API base: no dot segments or empty segments, even once decoded. */
function wsSafePath_(path) {
  if (!WS_PATH_RE.test(path)) return false;
  var decoded;
  try {
    decoded = decodeURIComponent(path);
  } catch (e) {
    return false;
  }
  var variants = [path, decoded];
  for (var i = 0; i < variants.length; i++) {
    var p = variants[i];
    if (/(^|\/)\.\.?(\/|$)/.test(p) || p.indexOf('//') >= 0 || p.indexOf('\\') >= 0) return false;
  }
  // Encoded '#', '?' and '@' are fine (calendar IDs contain them); control characters are not.
  return !/[\u0000-\u001f\u007f]/.test(decoded);
}

function wsQuery_(query) {
  if (!query || typeof query !== 'object') return '';
  var parts = [];
  Object.keys(query).sort().forEach(function (k) {
    var vals = query[k];
    if (!Array.isArray(vals)) vals = [vals];
    vals.forEach(function (v) {
      if (v === undefined || v === null) return;
      parts.push(encodeURIComponent(k) + '=' + encodeURIComponent(String(v)));
    });
  });
  return parts.join('&');
}

/** The lower-case host of an https:// URL, or '' (no userinfo, no other schemes). */
function wsHost_(url) {
  var m = /^https:\/\/([^\/?#]*)/i.exec(String(url || ''));
  if (!m) return '';
  var authority = m[1];
  if (!authority || authority.indexOf('@') >= 0 || authority.indexOf('\\') >= 0) return '';
  var host = authority.replace(/:\d+$/, '').toLowerCase();
  return /^[a-z0-9.-]+$/.test(host) ? host : '';
}

/**
 * Fetches a public https URL without credentials, following up to
 * WS_MAX_REDIRECTS redirects manually; every hop must be https (and, with
 * contentHostsOnly, on googleusercontent.com).
 */
function wsFetchPublic_(url, contentHostsOnly) {
  for (var hop = 0; hop <= WS_MAX_REDIRECTS; hop++) {
    var host = wsHost_(url);
    if (!host || (contentHostsOnly && !WS_CONTENT_HOST_RE.test(host))) {
      throw new BridgeError('failed', 'refusing to download from ' + (host || 'a non-https URL'));
    }
    var resp;
    try {
      resp = UrlFetchApp.fetch(url, { muteHttpExceptions: true, followRedirects: false });
    } catch (e) {
      throw new BridgeError('unavailable', 'download from ' + host + ' failed: ' + wsSafeError_(e).slice(0, 200));
    }
    var code = resp.getResponseCode();
    if (code < 300 || code >= 400) return resp;
    var loc = wsHeader_(resp, 'Location');
    if (!loc) return resp;
    if (/^\//.test(loc) && !/^\/\//.test(loc)) loc = 'https://' + host + loc;
    url = loc;
  }
  throw new BridgeError('failed', 'too many redirects');
}

/** Adds upload content: multipart (metadata + content) or a plain media upload. */
function wsAttachMedia_(spec, req) {
  if (req.api !== 'drive_upload') throw new BridgeError('bad_request', 'media is only allowed for drive_upload');
  var media = req.media;
  var bytes;
  var mimeType = String(media.mimeType || '');
  if (mimeType && !WS_MIME_RE.test(mimeType)) throw new BridgeError('bad_request', 'invalid media mimeType');
  if (media.data) {
    bytes = Utilities.base64Decode(String(media.data));
  } else if (media.url) {
    var got = wsFetchPublic_(String(media.url), false);
    if (!wsOK_(got.getResponseCode())) {
      throw new BridgeError('failed', 'could not download ' + wsHost_(media.url) + ': HTTP ' + got.getResponseCode());
    }
    var blob = got.getBlob();
    bytes = blob.getBytes();
    if (!mimeType) {
      var declared = wsHeader_(got, 'Content-Type').split(';')[0].trim() || blob.getContentType() || '';
      if (WS_MIME_RE.test(declared)) mimeType = declared;
    }
  } else {
    bytes = [];
  }
  if (!mimeType) mimeType = 'application/octet-stream';
  var hasMeta = req.body !== undefined && req.body !== null;
  var sep = spec.url.indexOf('?') >= 0 ? '&' : '?';
  if (hasMeta) {
    var boundary = 'gws_' + Utilities.getUuid().replace(/-/g, '');
    var head = Utilities.newBlob('--' + boundary + '\r\nContent-Type: application/json; charset=UTF-8\r\n\r\n' +
      JSON.stringify(req.body) + '\r\n--' + boundary + '\r\nContent-Type: ' + mimeType + '\r\n\r\n').getBytes();
    var tail = Utilities.newBlob('\r\n--' + boundary + '--\r\n').getBytes();
    if (head.length + bytes.length + tail.length > WS_MAX_UPLOAD_BYTES) throw new BridgeError('too_large', 'upload exceeds 49 MB');
    spec.url += sep + 'uploadType=multipart';
    spec.contentType = 'multipart/related; boundary=' + boundary;
    spec.payload = head.concat(bytes).concat(tail);
  } else {
    if (bytes.length > WS_MAX_UPLOAD_BYTES) throw new BridgeError('too_large', 'upload exceeds 49 MB');
    spec.url += sep + 'uploadType=media';
    spec.contentType = mimeType;
    spec.payload = bytes;
  }
}

function wsFetch_(spec) {
  try {
    return UrlFetchApp.fetch(spec.url, wsParams_(spec));
  } catch (e) {
    throw new BridgeError('unavailable', wsSafeError_(e).slice(0, 300));
  }
}

/** An exception message with URLs cut to scheme://host/path (signed query strings stay private). */
function wsSafeError_(e) {
  return errMsg_(e).replace(/https?:\/\/[^\s"'<>]+/gi, function (u) {
    var m = /^(https?:\/\/[^\/?#]*)([^?#]*)/i.exec(u);
    var host = (m && m[1]) || '';
    if (host.indexOf('@') >= 0) host = host.replace(/\/\/.*@/, '//');
    return host + ((m && m[2]) || '').slice(0, 80);
  });
}

function wsParams_(spec) {
  var p = {};
  Object.keys(spec).forEach(function (k) { if (k !== 'url') p[k] = spec[k]; });
  return p;
}

function wsOK_(code) {
  return code >= 200 && code < 300;
}

function wsHeader_(resp, name) {
  var h = (resp.getHeaders && resp.getHeaders()) || {};
  var want = name.toLowerCase();
  var keys = Object.keys(h);
  for (var i = 0; i < keys.length; i++) {
    if (keys[i].toLowerCase() === want) return String(h[keys[i]]);
  }
  return '';
}

/** UTF-8 size of a string. */
function wsByteLength_(text) {
  return /[^\u0000-\u007f]/.test(text) ? Utilities.newBlob(text).getBytes().length : text.length;
}

/** JSON (or short text) answer for the backend, with its UTF-8 size. */
function wsResponse_(resp, maxBytes) {
  var code = resp.getResponseCode();
  var text = resp.getContentText() || '';
  var size = wsByteLength_(text);
  if (size > maxBytes) {
    throw new BridgeError('too_large', 'the response is larger than the configured limit');
  }
  var mime = wsHeader_(resp, 'Content-Type').split(';')[0].trim();
  var out = { status: code };
  if (mime) out.mimeType = mime;
  if (text) {
    var parsed;
    var isJSON = /json/i.test(mime) || /^[\[{]/.test(text.trim());
    if (isJSON) {
      try { parsed = JSON.parse(text); } catch (e) { isJSON = false; }
    }
    if (isJSON) out.body = parsed;
    else out.text = text.slice(0, wsOK_(code) ? text.length : 2000);
  }
  Object.defineProperty(out, '_bytes', { value: size, enumerable: false });
  return out;
}

function wsBytesResult_(resp, maxBytes) {
  var blob = resp.getBlob();
  var bytes = blob.getBytes();
  if (bytes.length > maxBytes) throw new BridgeError('too_large', 'the file is larger than the configured limit');
  var mime = wsHeader_(resp, 'Content-Type').split(';')[0].trim() || blob.getContentType() || 'application/octet-stream';
  if (bytes.length === 0) return { result: { status: resp.getResponseCode(), text: '', mimeType: mime } };
  var out = { data: Utilities.base64Encode(bytes), size: bytes.length, mimeType: mime };
  var disp = wsHeader_(resp, 'Content-Disposition');
  var m = /filename\*?=(?:UTF-8'')?"?([^";]+)"?/i.exec(disp);
  if (m) {
    var name;
    try { name = decodeURIComponent(m[1]); } catch (e) { name = m[1]; }
    out.filename = name.replace(/[\u0000-\u001f\u007f]/g, '').slice(0, 255);
  }
  return out;
}

/** Downloads the googleusercontent.com URL named by field in a JSON answer (no token). */
function wsFollow_(resp, field, maxBytes) {
  var info = parseJSON_(resp.getContentText(), {});
  var url = String(info[field] || '');
  if (!WS_CONTENT_HOST_RE.test(wsHost_(url))) throw new BridgeError('failed', 'no downloadable ' + field + ' in the response');
  var got = wsFetchPublic_(url, true);
  if (!wsOK_(got.getResponseCode())) throw new BridgeError('failed', 'download failed: HTTP ' + got.getResponseCode());
  return wsBytesResult_(got, maxBytes);
}

/**
 * Runs up to 50 JSON requests. A request that could not be performed (network
 * error) is reported as {status: 0, error}: requests before it may already
 * have changed data, so their results are kept. Parallel requests run in
 * groups of WS_PARALLEL_GROUP; the response budget is checked as they arrive.
 */
function wsBatch_(requests, parallel, maxBytes, token) {
  if (!Array.isArray(requests) || requests.length === 0 || requests.length > WS_MAX_BATCH) {
    throw new BridgeError('bad_request', 'requests must hold 1 to ' + WS_MAX_BATCH + ' requests');
  }
  var specs = requests.map(function (r) {
    if (r && (r.media || r.download || r.follow)) throw new BridgeError('bad_request', 'downloads and uploads cannot be batched');
    return wsBuild_(r, token);
  });
  var out = [];
  var budget = maxBytes;
  var take = function (resp) {
    var r = wsResponse_(resp, Math.max(budget, 0));
    budget -= r._bytes;
    out.push(r);
  };
  var failed = function (e) {
    out.push({ status: 0, error: 'not completed: ' + wsSafeError_(e).slice(0, 200) });
  };
  var group = parallel ? WS_PARALLEL_GROUP : 1;
  for (var i = 0; i < specs.length; i += group) {
    var chunk = specs.slice(i, i + group);
    var resps = null;
    try {
      resps = chunk.length === 1 ? [UrlFetchApp.fetch(chunk[0].url, wsParams_(chunk[0]))] : UrlFetchApp.fetchAll(chunk);
    } catch (e) {
      // fetchAll gives no partial results: every request of the group may or may not have run.
      for (var j = 0; j < chunk.length; j++) failed(e);
      continue;
    }
    resps.forEach(function (resp) {
      try {
        take(resp);
      } catch (e) {
        if (!(e instanceof BridgeError && e.code === 'too_large')) throw e;
        // The request ran: keep its status even though its answer cannot be returned.
        out.push({ status: 0, httpStatus: resp.getResponseCode(),
          error: 'completed with HTTP ' + resp.getResponseCode() + ' but the response was too large to return' });
      }
    });
  }
  return { responses: out };
}

/**
 * Manual helper: checks that each REST API answers with the current
 * authorization (run it after updating appsscript.json and accepting the new
 * permissions). Logs one line per API; nothing is changed.
 */
function testWorkspaceApis() {
  var token = ScriptApp.getOAuthToken();
  var probes = [
    ['drive', '/about', { fields: 'user(emailAddress)' }],
    ['docs', '/documents/_probe_', null],
    ['sheets', '/spreadsheets/_probe_', null],
    ['slides', '/presentations/_probe_', null],
    ['calendar', '/users/me/calendarList', { maxResults: '1' }],
    ['tasks', '/users/@me/lists', { maxResults: '1' }],
    ['people', '/people/me', { personFields: 'names' }],
    ['gmail', '/settings/filters', null]
  ];
  probes.forEach(function (p) {
    var spec = wsBuild_({ api: p[0], method: 'GET', path: p[1], query: p[2] }, token);
    var resp = wsFetch_(spec);
    var code = resp.getResponseCode();
    // A 404 for a made-up document ID still proves the API is enabled and authorized.
    var ok = wsOK_(code) || code === 404 || code === 400;
    var detail = ok ? 'OK' : (parseJSON_(resp.getContentText(), {}).error || {}).message || ('HTTP ' + code);
    console.log(p[0] + ': ' + (ok ? 'OK' : 'FAILED (HTTP ' + code + ') ' + String(detail).slice(0, 200)));
  });
}
