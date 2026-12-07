/**
 * Zero-Auth Google Workspace MCP — Google Apps Script Core Runtime.
 *
 * Runs inside your Google account. It is the only component that touches Google
 * Workspace services or holds Google credentials. Service modules (Gmail.gs,
 * Workspace.gs for the Drive/Docs/Sheets/Slides/Calendar/Tasks/People REST
 * APIs, Forms.gs) register themselves on the global `GWS` registry so Core.gs can:
 *   1. report any outbound-action results that could not be delivered earlier,
 *   2. poll the Linux backend for pending actions across all services and execute
 *      them with an idempotent local journal,
 *   3. relay on-demand attachment / RPC requests (when no web app is deployed),
 *   4. run each registered service's incremental sync hook,
 *   5. serve fast, HMAC-SHA256 signed on-demand requests via doPost() (both v1
 *      Gmail attachment fetches and v2 generic Workspace RPC calls).
 *
 * Script Properties (Project Settings -> Script Properties):
 *   BACKEND_URL              https://<your hostname>        (required, https only)
 *   SYNC_SECRET              shared secret from the server  (required)
 *   BRIDGE_WEBAPP_SECRET     shared secret for web app doPost (or legacy ATTACHMENT_FETCH_SECRET)
 * Optional overrides use the names in DEFAULTS (core + each service's defaults).
 *
 * Core manual helpers (select in the editor's function menu, then Run):
 *   setup (Setup.gs: first-time setup), testBackendConnectivity, runFullSyncNow,
 *   installTrigger, removeTrigger,
 *   showStatus, resetSyncState
 */

var VERSION = '2.2.0';

// Order-independent global registry shared across all *.gs files in this project.
var GWS = (typeof GWS !== 'undefined' && GWS) || {
  services: {},
  actions: {},
  rpc: {},
  defaults: {}
};

var CORE_DEFAULTS = {
  RUN_BUDGET_MS: 45000,          // trigger runs stop starting new work after this
  MANUAL_RUN_BUDGET_MS: 300000,  // runFullSyncNow (Apps Script hard limit is 6 min)
  ACTIONS_PER_RUN: 5
};

// Backwards-compatible combined defaults helper.
function allDefaults_() {
  var merged = {};
  Object.keys(CORE_DEFAULTS).forEach(function (k) { merged[k] = CORE_DEFAULTS[k]; });
  Object.keys(GWS.defaults).forEach(function (k) { merged[k] = GWS.defaults[k]; });
  return merged;
}

// Script Property keys (kept compatible with existing school-email-sync installs).
var PROP = {
  STATE: 'SES_STATE',            // Gmail sync state {historyId, sweep, labelsAt, lastOkAt}
  QUEUE: 'SES_QUEUE',            // Gmail pending message IDs
  BACKOFF: 'SES_BACKOFF',        // {until, failures} while the backend is unreachable
  JOURNAL: 'SES_J_'              // + action ID: local record of outbound actions
};

var DAY_MS = 86400000;
var JOURNAL_MAX_AGE_MS = 14 * DAY_MS;
var ID_RE = /^[A-Za-z0-9_-]{1,128}$/;

var BRIDGE_WINDOW_MS = 120000;
var BRIDGE_MAX_BYTES = 26214400; // 25 MiB cap

// ---------------------------------------------------------------------------
// Errors

class BackendUnavailableError extends Error {
  constructor(message) { super(message); this.name = 'BackendUnavailableError'; }
}

class BackendRejectedError extends Error {
  constructor(status, code, message) {
    super('HTTP ' + status + (code ? ' ' + code : '') + ': ' + message);
    this.name = 'BackendRejectedError';
    this.status = status;
    this.code = code;
  }
}

class ConfigError extends Error {
  constructor(message) { super(message); this.name = 'ConfigError'; }
}

/** An on-demand bridge / attachment error, reported to the backend by code. */
class BridgeError extends Error {
  constructor(code, message) { super(message); this.name = 'BridgeError'; this.code = code; }
}
var AttachmentError = BridgeError;

function errMsg_(e) {
  return String((e && e.message) || e);
}

/** Workspace/Apps Script errors that are worth retrying later. */
function isTransientWorkspaceError_(e) {
  var msg = errMsg_(e);
  if (/rate ?limit|too many|quota|service invoked|try again|temporar|timed? ?out|backend error|internal error|service error|unavailable|server error|empty response/i.test(msg)) {
    return true;
  }
  var names = Object.keys(GWS.services);
  for (var i = 0; i < names.length; i++) {
    var svc = GWS.services[names[i]];
    if (svc && svc.isTransientError && svc.isTransientError(e)) return true;
  }
  return false;
}

function isNotFound_(e) {
  return /not ?found|404/i.test(errMsg_(e)) && !isTransientWorkspaceError_(e);
}

// ---------------------------------------------------------------------------
// Configuration and per-run context

function readConfig_(all) {
  var defaults = allDefaults_();
  var cfg = {};
  Object.keys(defaults).forEach(function (k) {
    var v = all[k];
    if (v === undefined || v === null || v === '') {
      cfg[k] = defaults[k];
    } else if (typeof defaults[k] === 'number') {
      var n = Number(v);
      if (!isFinite(n) || n <= 0) throw new ConfigError('Script Property ' + k + ' must be a positive number');
      cfg[k] = n;
    } else {
      cfg[k] = String(v);
    }
  });
  var url = String(all.BACKEND_URL || '').trim().replace(/\/+$/, '');
  if (!url) throw new ConfigError('Script Property BACKEND_URL is not set');
  if (!/^https:\/\/[^\s/]+$/.test(url)) {
    throw new ConfigError('BACKEND_URL must be https://<hostname> with no path (got "' + url + '")');
  }
  var secret = String(all.SYNC_SECRET || '').trim();
  if (secret.length < 32) throw new ConfigError('Script Property SYNC_SECRET is missing or shorter than 32 characters');
  cfg.BACKEND_URL = url;
  cfg.SYNC_SECRET = secret;
  cfg.skip = {};
  String(cfg.SKIP_LABELS || '').split(',').forEach(function (l) { if (l.trim()) cfg.skip[l.trim()] = true; });
  return cfg;
}

/** Config for read-only helpers that should work before the backend is set up. */
function readConfigLenient_() {
  return allDefaults_();
}

function newRun_(manual) {
  var props = PropertiesService.getScriptProperties();
  var all = props.getProperties();
  var cfg = readConfig_(all);
  var now = Date.now();
  return {
    props: props,
    all: all,
    cfg: cfg,
    manual: manual,
    start: now,
    deadline: now + (manual ? cfg.MANUAL_RUN_BUDGET_MS : cfg.RUN_BUDGET_MS),
    fetchCap: manual ? (cfg.MAX_FETCH_PER_RUN || 80) * 5 : (cfg.MAX_FETCH_PER_RUN || 80),
    state: parseJSON_(all[PROP.STATE], {}),
    queue: parseJSON_(all[PROP.QUEUE], []),
    savedState: all[PROP.STATE] || '',
    savedQueue: all[PROP.QUEUE] || '',
    stats: {
      historyChanges: 0, stateUpdated: 0, fetched: 0, inserted: 0, updated: 0, unchanged: 0,
      rejected: 0, skipped: 0, actionsDone: 0, actionsFailed: 0, attachmentsSent: 0, attachmentMeta: 0,
      draftsStored: 0, rpcSent: 0
    }
  };
}

function timeLeft_(run) {
  return run.deadline - Date.now();
}

function parseJSON_(s, fallback) {
  if (!s) return fallback;
  try { return JSON.parse(s); } catch (e) { return fallback; }
}

/** Writes Gmail sync state and queue together, and only when they changed. */
function persist_(run) {
  var state = JSON.stringify(run.state);
  var queue = JSON.stringify(run.queue);
  if (state === run.savedState && queue === run.savedQueue) return;
  var update = {};
  update[PROP.STATE] = state;
  update[PROP.QUEUE] = queue;
  run.props.setProperties(update);
  run.savedState = state;
  run.savedQueue = queue;
}

// ---------------------------------------------------------------------------
// Backend HTTP

function api_(run, method, path, body) {
  var params = {
    method: method,
    muteHttpExceptions: true,
    followRedirects: false,
    headers: { Authorization: 'Bearer ' + run.cfg.SYNC_SECRET }
  };
  if (body !== undefined) {
    params.contentType = 'application/json';
    params.payload = JSON.stringify(body);
  }
  var delays = [0, 1000, 4000];
  var last = '';
  for (var i = 0; i < delays.length; i++) {
    if (delays[i]) {
      if (timeLeft_(run) < delays[i] + 8000) break;
      Utilities.sleep(delays[i]);
    }
    var resp;
    try {
      resp = UrlFetchApp.fetch(run.cfg.BACKEND_URL + path, params);
    } catch (e) {
      last = errMsg_(e);
      continue;
    }
    var code = resp.getResponseCode();
    var text = resp.getContentText() || '';
    if (code >= 200 && code < 300) return text ? JSON.parse(text) : {};
    if (code === 429 || code >= 500) {
      last = 'HTTP ' + code;
      continue;
    }
    var info = parseJSON_(text, {}).error || {};
    var msg = info.message || text.replace(/\s+/g, ' ').slice(0, 200);
    if (code >= 300 && code < 400) msg = 'unexpected redirect (is Cloudflare Access or a redirect rule in front of the backend?)';
    throw new BackendRejectedError(code, info.code || '', msg);
  }
  throw new BackendUnavailableError(method.toUpperCase() + ' ' + path + ': ' + last);
}

// ---------------------------------------------------------------------------
// Trigger entry point

/** Installed as a one-minute time-driven trigger by installTrigger(). */
function syncTick() {
  var lock = LockService.getScriptLock();
  if (!lock.tryLock(500)) return; // the previous run is still working
  try {
    runSync_(false);
  } finally {
    lock.releaseLock();
  }
}

function runSync_(manual) {
  var run;
  try {
    run = newRun_(manual);
  } catch (e) {
    if (manual || !(e instanceof ConfigError)) throw e;
    console.error('sync: ' + errMsg_(e));
    return null;
  }
  if (!manual) {
    var b = parseJSON_(run.all[PROP.BACKOFF], null);
    if (b && b.until > Date.now()) return null;
  }
  try {
    flushJournal_(run);
    processActions_(run);
    Object.keys(GWS.services).sort().forEach(function (name) {
      var svc = GWS.services[name];
      if (svc && svc.sync && timeLeft_(run) > 5000) {
        svc.sync(run);
      }
    });
    if (run.all[PROP.BACKOFF]) run.props.deleteProperty(PROP.BACKOFF);
  } catch (e) {
    persist_(run);
    if (e instanceof BackendUnavailableError) {
      var wait = backoff_(run, 0);
      console.warn('sync: backend unreachable (' + e.message + '); next try in ' + Math.round(wait / 1000) + 's');
    } else if (e instanceof BackendRejectedError && (e.status === 401 || e.status === 403)) {
      backoff_(run, 15 * 60000);
      console.error('sync: backend refused the request (' + e.message + '). Check SYNC_SECRET and Cloudflare settings; retrying in 15 min.');
    } else if (isTransientWorkspaceError_(e)) {
      console.warn('sync: Google Workspace temporarily unavailable: ' + errMsg_(e));
    } else {
      logSummary_(run, true);
      throw e; // a real bug: let Apps Script record the failure
    }
    if (manual) throw e;
  }
  logSummary_(run, manual);
  return run.stats;
}

/** Exponential backoff while the backend is unreachable: 1, 2, 4, 8, then 15 min. */
function backoff_(run, fixedMs) {
  var prev = parseJSON_(run.all[PROP.BACKOFF], { failures: 0 });
  var failures = (prev.failures || 0) + 1;
  var wait = fixedMs || Math.min(15 * 60000, 60000 * Math.pow(2, failures - 1));
  run.props.setProperty(PROP.BACKOFF, JSON.stringify({ until: Date.now() + wait, failures: failures }));
  return wait;
}

function logSummary_(run, force) {
  var s = run.stats;
  var busy = s.historyChanges || s.inserted || s.updated || s.stateUpdated || s.rejected ||
    s.actionsDone || s.actionsFailed || s.attachmentsSent || s.rpcSent ||
    run.queue.length || run.state.sweep || run.state.attScan;
  if (!busy && !force) return;
  var parts = [
    'new ' + s.inserted,
    'state ' + (s.updated + s.stateUpdated),
    'fetched ' + s.fetched
  ];
  if (s.unchanged) parts.push('already stored ' + s.unchanged);
  if (s.skipped) parts.push('skipped ' + s.skipped);
  if (s.rejected) parts.push('rejected ' + s.rejected);
  if (s.actionsDone || s.actionsFailed) parts.push('actions ok ' + s.actionsDone + ' failed ' + s.actionsFailed);
  if (s.attachmentsSent) parts.push('attachments sent ' + s.attachmentsSent);
  if (s.rpcSent) parts.push('rpc sent ' + s.rpcSent);
  if (s.draftsStored) parts.push('drafts updated ' + s.draftsStored);
  if (run.queue.length) parts.push('queued ' + run.queue.length);
  if (run.state.sweep) parts.push(run.state.sweep.kind + ' scan in progress (' + run.state.sweep.scanned + ' checked)');
  if (run.state.attScan) parts.push('attachment scan in progress (' + run.state.attScan.scanned + ' checked, ' +
    run.state.attScan.updated + ' updated)');
  console.log('sync: ' + parts.join(', ') + ' [' + ((Date.now() - run.start) / 1000).toFixed(1) + 's]');
}

// ---------------------------------------------------------------------------
// Outbound actions & poll relay

var RELAY_POLL_ROUNDS = 8;    // polls per run while relayed requests keep arriving
var RELAY_FOLLOW_UP_MS = 700; // pause so a tool's follow-up request reaches the backend

function processActions_(run) {
  if (timeLeft_(run) < 15000) return;
  for (var round = 0; round < RELAY_POLL_ROUNDS; round++) {
    var resp = api_(run, 'post', '/v1/actions/poll', { limit: run.cfg.ACTIONS_PER_RUN });
    // Relayed requests first: an MCP client is waiting for each of them.
    var rpcs = resp.rpcRequests || [];
    rpcs.forEach(function (r) {
      if (timeLeft_(run) > 12000) relayRPC_(run, r);
      else relayRPCNotStarted_(run, r);
    });
    var actions = resp.actions || [];
    for (var i = 0; i < actions.length; i++) {
      if (timeLeft_(run) < 10000) {
        console.warn('actions: out of time; ' + (actions.length - i) + ' action(s) will be offered again after their lease');
        return;
      }
      executeAction_(run, actions[i]);
    }
    var atts = resp.attachmentRequests || [];
    atts.forEach(function (r) {
      if (timeLeft_(run) > 15000 && typeof relayAttachment_ === 'function') relayAttachment_(run, r);
    });
    // A tool often needs several calls in a row (metadata, then content):
    // poll again shortly so the next one is served in this run, not in a minute.
    if ((!rpcs.length && !atts.length) || timeLeft_(run) < 15000) return;
    Utilities.sleep(RELAY_FOLLOW_UP_MS);
  }
}

/** Tells the backend a claimed request was not started (it is safe to retry). */
function relayRPCNotStarted_(run, r) {
  if (timeLeft_(run) < 3000) return;
  try {
    api_(run, 'post', '/v1/rpc/relay/' + encodeURIComponent(String(r.id || '')),
      { ok: false, error: { code: 'unavailable', message: 'Apps Script ran out of time before starting it; nothing was changed' } });
  } catch (e) {
    if (!(e instanceof BackendRejectedError)) throw e;
  }
}

function journalKey_(id) {
  return PROP.JOURNAL + id;
}

function executeAction_(run, action) {
  var key = journalKey_(action.id);
  var prior = parseJSON_(run.props.getProperty(key), null);
  if (prior && prior.s === 'failed') {
    run.props.deleteProperty(key);
    prior = null;
  }
  if (prior) {
    prior.c = action.claimId;
    run.props.setProperty(key, JSON.stringify(prior));
    reportJournal_(run, action.id, prior);
    return;
  }

  var entry = { s: 'attempting', c: action.claimId, type: action.type, t: Date.now() };
  run.props.setProperty(key, JSON.stringify(entry));
  try {
    entry.r = dispatchAction_(action);
    entry.s = 'sent';
  } catch (e) {
    entry.s = 'failed';
    entry.e = errMsg_(e).slice(0, 500);
    entry.retry = isTransientWorkspaceError_(e);
  }
  entry.t = Date.now();
  run.props.setProperty(key, JSON.stringify(entry));
  reportJournal_(run, action.id, entry);
}

function dispatchAction_(action) {
  var spec = GWS.actions[action.type];
  if (!spec || typeof spec.run !== 'function') {
    throw new Error('unsupported action type: ' + action.type);
  }
  return spec.run(action.payload || {}, action);
}

function reportJournal_(run, id, entry) {
  var key = journalKey_(id);
  var path = '/v1/actions/' + encodeURIComponent(id);
  var spec = GWS.actions[entry.type] || {};
  try {
    if (entry.s === 'sent') {
      api_(run, 'post', path + '/complete', { claimId: entry.c || '', result: entry.r || {} });
      run.stats.actionsDone++;
      var detail = spec.doneText ? spec.doneText(entry.r || {}, entry.type) : 'done';
      console.log('action ' + id + ' (' + entry.type + '): ' + detail);
    } else {
      var uncertain = entry.s === 'attempting';
      var repeatable = uncertain && !!spec.idempotent;
      var hint = spec.uncertainHint || 'Google Workspace';
      var msg = !uncertain ? entry.e : repeatable
        ? 'the script stopped while performing this action; it is safe to repeat, so it will be retried'
        : 'outcome unknown: the script stopped while performing this action, so it was not retried (check ' + hint + ')';
      api_(run, 'post', path + '/fail', { claimId: entry.c, error: msg, retryable: repeatable || (!uncertain && !!entry.retry) });
      run.stats.actionsFailed++;
      console.warn('action ' + id + ' (' + entry.type + '): ' + (uncertain ? 'uncertain' : 'failed') + ' - ' + msg);
    }
    run.props.deleteProperty(key);
  } catch (e) {
    if (e instanceof BackendRejectedError && e.status === 404) {
      run.props.deleteProperty(key);
      console.warn('action ' + id + ': unknown to the backend; dropping its journal entry');
    } else if (e instanceof BackendRejectedError && e.status === 409) {
      if (entry.s === 'failed') run.props.deleteProperty(key);
    } else {
      throw e;
    }
  }
}

function flushJournal_(run) {
  Object.keys(run.all).forEach(function (k) {
    if (k.indexOf(PROP.JOURNAL) !== 0) return;
    var id = k.slice(PROP.JOURNAL.length);
    var entry = parseJSON_(run.all[k], null);
    if (!entry) {
      run.props.deleteProperty(k);
      return;
    }
    if (Date.now() - (entry.t || 0) > JOURNAL_MAX_AGE_MS) {
      console.error('action ' + id + ': result (' + entry.s + ') could not be reported for 14 days; dropping it');
      run.props.deleteProperty(k);
      return;
    }
    reportJournal_(run, id, entry);
  });
}

// ---------------------------------------------------------------------------
// Signed Web App bridge (doPost / doGet) & generic RPC relay

/** Web app entry point: handles v1 Gmail attachment requests and v2 Workspace RPC calls. */
function doPost(e) {
  var out;
  try {
    out = serveBridgeRequest_(String((e && e.postData && e.postData.contents) || ''));
  } catch (err) {
    out = { ok: false, error: bridgeErrorInfo_(err) };
  }
  return ContentService.createTextOutput(JSON.stringify(out)).setMimeType(ContentService.MimeType.JSON);
}

/** Opening the /exec URL in a browser shows this; useful to check deployment access. */
function doGet() {
  var services = Object.keys(GWS.services).sort().join(', ') || 'none';
  var out = {
    ok: false,
    error: {
      code: 'method',
      message: 'Zero-Auth Google Workspace MCP bridge endpoint ' + VERSION + ' (services: ' + services + '; attachment endpoint): POST only'
    }
  };
  return ContentService.createTextOutput(JSON.stringify(out)).setMimeType(ContentService.MimeType.JSON);
}

function bridgeSecret_() {
  var props = PropertiesService.getScriptProperties();
  var secret = String(props.getProperty('BRIDGE_WEBAPP_SECRET') || props.getProperty('ATTACHMENT_FETCH_SECRET') || '').trim();
  if (secret.length < 32) {
    throw new BridgeError('not_configured', 'Script Property BRIDGE_WEBAPP_SECRET (or ATTACHMENT_FETCH_SECRET) is missing or shorter than 32 characters');
  }
  return secret;
}

function bridgeErrorInfo_(err) {
  if (err instanceof BridgeError) return { code: err.code, message: err.message };
  if (isNotFound_(err)) return { code: 'not_found', message: 'Google Workspace has no such item' };
  var transient = isTransientWorkspaceError_(err);
  if (!transient) console.warn('bridge: ' + errMsg_(err));
  return { code: transient ? 'unavailable' : 'failed', message: errMsg_(err).slice(0, 300) };
}

function checkTimestampAndNonce_(ts, nonce) {
  if (Math.abs(Date.now() - ts) > BRIDGE_WINDOW_MS) {
    throw new BridgeError('expired', 'request timestamp is more than 2 minutes off');
  }
  var cache = CacheService.getScriptCache();
  if (cache.get('ses_nonce_' + nonce)) throw new BridgeError('replayed', 'request was already used');
  cache.put('ses_nonce_' + nonce, '1', 600);
}

var BRIDGE_MAX_REQUEST_CHARS = 12 * 1024 * 1024; // v2 requests may carry uploads (8 MiB of JSON + base64)

function serveBridgeRequest_(raw) {
  var secret = bridgeSecret_();
  var req = raw.length <= BRIDGE_MAX_REQUEST_CHARS ? parseJSON_(raw, null) : null;
  if (!req || (req.v !== 1 && req.v !== 2)) throw new BridgeError('bad_request', 'invalid request');
  if (req.v === 1) {
    if (raw.length > 4096) throw new BridgeError('bad_request', 'invalid request');
    return serveAttachmentV1_(secret, req);
  }
  return serveRPCV2_(secret, req);
}

/** Legacy v1 signed Gmail attachment download (kept for backward compatibility). */
function serveAttachmentV1_(secret, req) {
  var ts = Number(req.ts);
  var nonce = String(req.nonce || '');
  var id = String(req.messageId || '');
  var key = String(req.attachmentId || '');
  var maxBytes = Number(req.maxBytes);
  if (!isFinite(ts) || !/^[0-9a-f]{32}$/.test(nonce) || !ID_RE.test(id) || !ATTACHMENT_KEY_RE.test(key) ||
    !(maxBytes > 0 && maxBytes <= BRIDGE_MAX_BYTES && Math.floor(maxBytes) === maxBytes)) {
    throw new BridgeError('bad_request', 'invalid request');
  }
  var expected = hmacHex_(secret, ['school-email-sync attachment request v1', ts, nonce, id, key, maxBytes].join('\n'));
  if (!safeEqual_(expected, String(req.sig || ''))) throw new BridgeError('unauthorized', 'invalid signature');
  checkTimestampAndNonce_(ts, nonce);

  if (typeof downloadAttachment_ !== 'function') {
    throw new BridgeError('unknown_method', 'gmail.get_attachment');
  }
  var att = downloadAttachment_(id, key, maxBytes);
  var digest = sha256Hex_(att.data);
  att.ok = true;
  att.v = 1;
  att.nonce = nonce;
  att.sha256 = digest;
  att.sig = hmacHex_(secret, ['school-email-sync attachment response v1', nonce, att.size, digest].join('\n'));
  return att;
}

/** Generic v2 signed Workspace RPC (for Drive, Docs, Slides, Calendar, ...). */
function serveRPCV2_(secret, req) {
  var ts = Number(req.ts);
  var nonce = String(req.nonce || '');
  var method = String(req.method || '');
  var maxBytes = Number(req.maxBytes || BRIDGE_MAX_BYTES);
  if (!isFinite(ts) || !/^[0-9a-f]{32}$/.test(nonce) || !/^[a-z][a-z0-9_.-]{1,64}$/.test(method) ||
    !(maxBytes > 0 && maxBytes <= BRIDGE_MAX_BYTES && Math.floor(maxBytes) === maxBytes)) {
    throw new BridgeError('bad_request', 'invalid request');
  }
  // params is the exact JSON text the backend signed (re-serializing parsed JSON
  // here would not reproduce Go's escaping, so the signature covers the string).
  if (typeof req.params !== 'string') throw new BridgeError('bad_request', 'invalid request');
  var paramsHash = sha256Hex_(req.params);
  var expected = hmacHex_(secret, ['gws-mcp rpc request v2', ts, nonce, method, paramsHash, maxBytes].join('\n'));
  if (!safeEqual_(expected, String(req.sig || ''))) throw new BridgeError('unauthorized', 'invalid signature');
  checkTimestampAndNonce_(ts, nonce);

  var handler = GWS.rpc[method];
  if (typeof handler !== 'function') {
    throw new BridgeError('unknown_method', method);
  }
  var params = parseJSON_(req.params, null);
  if (!params || typeof params !== 'object') throw new BridgeError('bad_request', 'params must be a JSON object');
  var res = handler(params, maxBytes) || {};
  var out = { ok: true, v: 2, nonce: nonce };
  var payloadToHash;
  if (res.data !== undefined && res.data !== '') {
    out.data = res.data;
    out.size = res.size !== undefined ? res.size : base64Bytes_(res.data);
    if (res.mimeType) out.mimeType = String(res.mimeType);
    if (res.filename) out.filename = String(res.filename);
    payloadToHash = out.data;
  } else {
    out.result = res.result !== undefined ? res.result : res;
    out.size = 0;
    payloadToHash = JSON.stringify(out.result);
  }
  out.sha256 = sha256Hex_(payloadToHash);
  // The signature covers every field the backend uses.
  out.sig = hmacHex_(secret, ['gws-mcp rpc response v2', nonce, out.size, out.sha256,
    out.mimeType || '', out.filename || ''].join('\n'));
  return out;
}

/** Relay mode for generic v2 RPC requests (Drive, Docs, Slides, ...). */
function relayRPC_(run, r) {
  var body;
  try {
    var method = String(r.method || '');
    var handler = GWS.rpc[method];
    if (typeof handler !== 'function') {
      throw new BridgeError('unknown_method', method);
    }
    var maxBytes = Math.min(Number(r.maxBytes) || BRIDGE_MAX_BYTES, BRIDGE_MAX_BYTES);
    var res = handler(r.params || {}, maxBytes) || {};
    body = { ok: true };
    if (res.data !== undefined && res.data !== '') {
      body.data = res.data;
      body.size = res.size !== undefined ? res.size : base64Bytes_(res.data);
      if (res.mimeType) body.mimeType = res.mimeType;
      if (res.filename) body.filename = res.filename;
    } else {
      body.result = res.result !== undefined ? res.result : res;
    }
  } catch (e) {
    body = { ok: false, error: bridgeErrorInfo_(e) };
  }
  var path = '/v1/rpc/relay/' + encodeURIComponent(String(r.id || ''));
  try {
    api_(run, 'post', path, body);
    if (body.ok) run.stats.rpcSent++;
  } catch (e) {
    if (!(e instanceof BackendRejectedError)) throw e; // backend unreachable: stop this run
    if (e.status === 404 || e.status === 410) return;  // nobody wants it any more
    // The backend refused this result (too large, malformed): tell the caller
    // instead of leaving it waiting, and go on with the other requests.
    console.warn('rpc ' + String(r.method || '') + ': the backend refused its result (' + e.message + ')');
    try {
      api_(run, 'post', path, { ok: false, error: { code: e.status === 413 ? 'too_large' : 'failed',
        message: 'the result could not be delivered to the server (HTTP ' + e.status + ')' } });
    } catch (e2) {
      if (!(e2 instanceof BackendRejectedError)) throw e2;
    }
  }
}

// ---------------------------------------------------------------------------
// Crypto & encoding helpers

function toBase64_(data) {
  if (typeof data !== 'string') return Utilities.base64Encode(data);
  var b64 = data.replace(/-/g, '+').replace(/_/g, '/').replace(/\s+/g, '');
  while (b64.length % 4) b64 += '=';
  return b64;
}

function base64Bytes_(b64) {
  var pad = b64.slice(-2) === '==' ? 2 : (b64.slice(-1) === '=' ? 1 : 0);
  return b64.length / 4 * 3 - pad;
}

function bytesHex_(bytes) {
  return bytes.map(function (b) { return ('0' + (b & 0xff).toString(16)).slice(-2); }).join('');
}

function hmacHex_(key, value) {
  return bytesHex_(Utilities.computeHmacSha256Signature(value, key, Utilities.Charset.UTF_8));
}

function sha256Hex_(value) {
  return bytesHex_(Utilities.computeDigest(Utilities.DigestAlgorithm.SHA_256, value, Utilities.Charset.UTF_8));
}

function safeEqual_(a, b) {
  if (a.length !== b.length) return false;
  var diff = 0;
  for (var i = 0; i < a.length; i++) diff |= a.charCodeAt(i) ^ b.charCodeAt(i);
  return diff === 0;
}

// ---------------------------------------------------------------------------
// Core manual helpers (run from the Apps Script editor)

/** Checks HTTPS reachability, the shared secret, and the backend API. */
function testBackendConnectivity() {
  var run = newRun_(true);
  var health = UrlFetchApp.fetch(run.cfg.BACKEND_URL + '/healthz', { muteHttpExceptions: true, followRedirects: false });
  var code = health.getResponseCode();
  console.log('GET ' + run.cfg.BACKEND_URL + '/healthz -> HTTP ' + code + ' ' + health.getContentText().slice(0, 120));
  if (code !== 200) {
    throw new Error('Backend health check failed (HTTP ' + code + '). 502/530 usually means the server or tunnel is down; ' +
      '403 or an HTML page usually means a Cloudflare security setting is blocking Apps Script.');
  }
  var ping = api_(run, 'get', '/v1/sync/ping');
  console.log('Authenticated ping OK: backend ' + ping.version + ', services [' + (ping.services || []).join(', ') + '], server time ' + ping.serverTime);
  if (GWS.services.gmail) {
    api_(run, 'post', '/v1/sync/known', { ids: [] });
  }
  console.log('Backend connectivity OK.');
}

/** Runs one sync now (up to ~5 minutes of work), ignoring any backoff. */
function runFullSyncNow() {
  var lock = LockService.getScriptLock();
  if (!lock.tryLock(30000)) throw new Error('A sync run is in progress; try again in a minute.');
  try {
    var stats = runSync_(true);
    console.log('Run finished: ' + JSON.stringify(stats));
  } finally {
    lock.releaseLock();
  }
}

/** Installs the one-minute trigger. Safe to run again: it replaces any existing one. */
function installTrigger() {
  readConfig_(PropertiesService.getScriptProperties().getProperties());
  removeTrigger();
  ScriptApp.newTrigger('syncTick').timeBased().everyMinutes(1).create();
  console.log('Installed: syncTick now runs every minute.');
}

/** Removes the sync trigger(s). Sync state is kept, so installTrigger resumes where it stopped. */
function removeTrigger() {
  var n = 0;
  ScriptApp.getProjectTriggers().forEach(function (t) {
    if (t.getHandlerFunction() === 'syncTick') {
      ScriptApp.deleteTrigger(t);
      n++;
    }
  });
  console.log('Removed ' + n + ' syncTick trigger(s).');
}

/** Logs the local bridge and service sync state (no secrets). */
function showStatus() {
  var all = PropertiesService.getScriptProperties().getProperties();
  var backoff = parseJSON_(all[PROP.BACKOFF], null);
  var journal = Object.keys(all).filter(function (k) { return k.indexOf(PROP.JOURNAL) === 0; });
  var triggers = ScriptApp.getProjectTriggers().filter(function (t) { return t.getHandlerFunction() === 'syncTick'; });
  var hasBridgeSecret = !!(all.BRIDGE_WEBAPP_SECRET || all.ATTACHMENT_FETCH_SECRET);
  var lines = [
    'version ' + VERSION,
    'services: ' + (Object.keys(GWS.services).sort().join(', ') || 'none'),
    'BACKEND_URL ' + (all.BACKEND_URL || '(not set)') + ', SYNC_SECRET ' + (all.SYNC_SECRET ? 'set' : '(not set)'),
    'triggers: ' + triggers.length,
    'BRIDGE_WEBAPP_SECRET / ATTACHMENT_FETCH_SECRET ' + (hasBridgeSecret ? 'set' : '(not set: web app disabled, relay only)'),
    'unreported actions: ' + journal.length,
    'backoff: ' + (backoff && backoff.until > Date.now() ? 'until ' + new Date(backoff.until).toISOString() : 'none')
  ];
  Object.keys(GWS.services).sort().forEach(function (name) {
    var svc = GWS.services[name];
    if (svc && svc.statusLines) {
      lines = lines.concat(svc.statusLines(all));
    }
  });
  console.log(lines.join('\n'));
}

/** Forgets local sync positions across all registered services. Unreported action results are kept. */
function resetSyncState() {
  var lock = LockService.getScriptLock();
  if (!lock.tryLock(30000)) throw new Error('A sync run is in progress; try again in a minute.');
  try {
    var props = PropertiesService.getScriptProperties();
    props.deleteProperty(PROP.BACKOFF);
    Object.keys(GWS.services).sort().forEach(function (name) {
      var svc = GWS.services[name];
      if (svc && svc.reset) svc.reset(props);
    });
    console.log('Sync state cleared (unreported action results were kept).');
  } finally {
    lock.releaseLock();
  }
}
