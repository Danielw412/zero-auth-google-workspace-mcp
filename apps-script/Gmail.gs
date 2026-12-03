/**
 * Zero-Auth Google Workspace MCP — Gmail Service Module (Gmail.gs).
 *
 * Self-registers with Core.gs via the global `GWS` registry:
 *   - incremental Gmail history sync, backfill sweeps, labels, and Drafts sync,
 *   - outbound actions: send, reply, forward, drafts, draft edits/send/delete, modify,
 *   - on-demand attachment download (both v1 attachment protocol and v2 RPC),
 *   - manual Gmail helpers: testGmailRead, testGmailSend, startBackfill,
 *     startAttachmentBackfill.
 */

var GWS = (typeof GWS !== 'undefined' && GWS) || {
  services: {},
  actions: {},
  rpc: {},
  defaults: {}
};

var GMAIL_DEFAULTS = {
  INITIAL_SYNC_DAYS: 30,         // how far back the first run imports
  RECOVERY_SYNC_DAYS_MAX: 30,    // cap for the re-scan after Gmail history expires
  BACKFILL_DAYS: 365,            // startBackfill()
  MAX_FETCH_PER_RUN: 80,         // full message reads per run
  BATCH_MAX_MESSAGES: 20,        // messages per upload
  BATCH_MAX_CHARS: 2000000,      // approximate characters per upload
  MAX_TEXT_CHARS: 200000,        // plain-text body cap (rest is dropped, flagged truncated)
  MAX_HTML_CHARS: 400000,        // HTML body cap
  MAX_HEADER_CHARS: 8000,
  LABEL_REFRESH_HOURS: 6,
  QUEUE_MAX: 400,                // pending message IDs kept in Script Properties
  SKIP_LABELS: 'DRAFT,SPAM,TRASH,CHAT'
};

Object.keys(GMAIL_DEFAULTS).forEach(function (k) { GWS.defaults[k] = GMAIL_DEFAULTS[k]; });

var DRAFTS_REFRESH_MS = 30 * 60000; // full drafts list at least this often
var ATTACHMENT_KEY_RE = /^(#\d{1,3}|[0-9A-Za-z.]{1,64})$/; // MIME part ID, or "#<position>"
var ATTACHMENT_MAX_BYTES = 26214400; // Gmail's own limit (25 MB)

// Gmail partial response with the MIME tree only: no bodies, no attachment data.
var MIME_PART_FIELDS = 'partId,mimeType,filename,headers,body/attachmentId,body/size';
var MIME_FIELDS = 'id,payload(' + nestedPartFields_(12) + ')';

function nestedPartFields_(depth) {
  return depth ? MIME_PART_FIELDS + ',parts(' + nestedPartFields_(depth - 1) + ')' : MIME_PART_FIELDS;
}

function isDraftAction_(type) {
  return type === 'draft' || type === 'draft_reply' || type === 'draft_forward' || type === 'draft_update';
}

function gmailDoneText_(r, type) {
  if (type === 'modify') {
    return 'changed ' + (r.modified || 0) + ' email(s)/conversation(s)' +
      (r.missing && r.missing.length ? '; ' + r.missing.length + ' no longer in Gmail' : '');
  }
  if (type === 'draft_delete') return 'draft deleted';
  return (isDraftAction_(type) ? 'saved as draft ' : 'sent as message ') + r.messageId;
}

function isTransientGmailError_(e) {
  return /rate ?limit|too many|quota|service invoked|try again|temporar|timed? ?out|backend error|internal error|service error|unavailable|server error|empty response/i
    .test(errMsg_(e));
}

function syncGmailService_(run) {
  refreshLabelsIfDue_(run);
  syncMail_(run);
  syncDrafts_(run);
}

function gmailStatusLines_(all) {
  var st = parseJSON_(all[PROP.STATE], {});
  var queue = parseJSON_(all[PROP.QUEUE], []);
  return [
    'gmail.historyId: ' + (st.historyId || '(not started)'),
    'gmail.last successful run: ' + (st.lastOkAt ? new Date(st.lastOkAt).toISOString() : 'never'),
    'gmail.scan: ' + (st.sweep ? st.sweep.kind + ', ' + st.sweep.scanned + ' checked' : 'none'),
    'gmail.attachment scan: ' + (st.attScan ? st.attScan.scanned + ' checked, ' + st.attScan.updated + ' updated' : 'none'),
    'gmail.drafts list sent: ' + (st.draftsAt ? new Date(st.draftsAt).toISOString() : 'never'),
    'gmail.queued messages: ' + queue.length
  ];
}

function resetGmailState_(props) {
  props.deleteProperty(PROP.STATE);
  props.deleteProperty(PROP.QUEUE);
}

// Register Gmail service, outbound actions, and v2 RPC handler with Core.gs.
GWS.services.gmail = {
  sync: syncGmailService_,
  statusLines: gmailStatusLines_,
  reset: resetGmailState_,
  isTransientError: isTransientGmailError_
};

[
  'send', 'reply', 'forward', 'draft', 'draft_reply', 'draft_forward',
  'modify', 'draft_update', 'draft_delete', 'draft_send'
].forEach(function (type) {
  var idempotent = (type === 'modify' || type === 'draft_delete');
  var hint = (isDraftAction_(type) || type === 'draft_delete') ? 'the Drafts folder' : 'the Sent folder';
  GWS.actions[type] = {
    idempotent: idempotent,
    uncertainHint: hint,
    doneText: gmailDoneText_,
    run: function (payload, action) { return performAction_(action); }
  };
});

GWS.rpc['gmail.get_attachment'] = function (params, maxBytes) {
  return downloadAttachment_(
    String((params && params.messageId) || ''),
    String((params && params.attachmentId) || ''),
    maxBytes
  );
};

// ---------------------------------------------------------------------------
// Outbound Gmail actions

function performAction_(action) {
  var p = action.payload || {};
  switch (action.type) {
    case 'modify': return performModify_(p);
    case 'draft_update': return performDraftUpdate_(p);
    case 'draft_send': return performDraftSend_(p);
    case 'draft_delete': return performDraftDelete_(p);
  }
  var opts = {};
  if (p.cc && p.cc.length) opts.cc = p.cc.join(',');
  if (p.bcc && p.bcc.length) opts.bcc = p.bcc.join(',');
  if (p.htmlBody) opts.htmlBody = p.htmlBody;
  var files = loadAttachments_(p.attachments);
  if (files.length) opts.attachments = files;
  var draft;
  if (action.type === 'send' || action.type === 'draft') {
    if (action.type === 'send' && (!p.to || !p.to.length)) throw new Error('send: no recipients');
    draft = GmailApp.createDraft((p.to || []).join(','), p.subject || '', p.body || '', opts);
  } else if (action.type === 'reply' || action.type === 'draft_reply') {
    var target = findReplyTarget_(p);
    // Draft replies stay in the original Gmail thread (same subject and references).
    draft = p.replyAll ? target.createDraftReplyAll(p.body || '', opts) : target.createDraftReply(p.body || '', opts);
  } else if (action.type === 'forward' || action.type === 'draft_forward') {
    if (action.type === 'forward' && (!p.to || !p.to.length)) throw new Error('forward: no recipients');
    draft = createForwardDraft_(p, opts);
  } else {
    throw new Error('unsupported action type: ' + action.type);
  }
  if (isDraftAction_(action.type)) {
    var saved = draft.getMessage();
    return { messageId: saved.getId(), threadId: saved.getThread().getId(), draftId: draft.getId() };
  }
  var sent = draft.send();
  return { messageId: sent.getId(), threadId: sent.getThread().getId() };
}

/** Downloads files from other emails (payload.attachments) as blobs to attach. */
function loadAttachments_(refs) {
  return (refs || []).map(function (r) {
    var a = downloadAttachment_(String(r.messageId || ''), String(r.attachmentId || ''), ATTACHMENT_MAX_BYTES);
    return Utilities.newBlob(Utilities.base64Decode(a.data), a.mimeType || 'application/octet-stream', a.filename || 'attachment');
  });
}

function escapeHtml_(s) {
  return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}

/**
 * A forward as a new draft: the note, Gmail's "Forwarded message" header block
 * and the original text and HTML, with the original's attachments (inline
 * pictures of the original HTML are not carried over).
 */
function createForwardDraft_(p, opts) {
  var m = null;
  try {
    m = GmailApp.getMessageById(p.messageId);
  } catch (e) {
    if (isTransientGmailError_(e)) throw e;
  }
  if (!m) throw new Error('forward: message ' + p.messageId + ' was not found in Gmail');
  var subject = String(m.getSubject() || '');
  if (!/^\s*(fwd?|fw)\s*:/i.test(subject)) subject = 'Fwd: ' + subject;
  var lines = [
    '---------- Forwarded message ---------',
    'From: ' + m.getFrom(),
    'Date: ' + (m.getHeader('Date') || String(m.getDate())),
    'Subject: ' + m.getSubject(),
    'To: ' + m.getTo()
  ];
  if (m.getCc()) lines.push('Cc: ' + m.getCc());
  var note = String(p.body || '');
  var text = (note ? note + '\n\n' : '') + lines.join('\n') + '\n\n' + m.getPlainBody();
  opts.htmlBody = (note ? '<div>' + escapeHtml_(note).replace(/\n/g, '<br>') + '</div><br>' : '') +
    '<div class="gmail_quote">' + lines.map(escapeHtml_).join('<br>') + '<br><br>' + m.getBody() + '</div>';
  opts.attachments = m.getAttachments({ includeInlineImages: false }).concat(opts.attachments || []);
  return GmailApp.createDraft((p.to || []).join(','), subject, text, opts);
}

/**
 * Adds/removes labels on emails (batchModify) and conversations, then moves them
 * to or from the trash. IDs Gmail no longer has are reported, not fatal.
 */
function performModify_(p) {
  var add = p.addLabelIds || [];
  var remove = p.removeLabelIds || [];
  var missing = [];
  var gone = {};
  var lost = function (id, e) {
    if (!isNotFound_(e)) throw e;
    if (!gone[id]) missing.push(id);
    gone[id] = true;
  };
  var msgIds = (p.messageIds || []).filter(function (id) { return ID_RE.test(id); });
  var threadIds = (p.threadIds || []).filter(function (id) { return ID_RE.test(id); });
  if (add.length || remove.length) {
    if (msgIds.length) {
      try {
        Gmail.Users.Messages.batchModify({ ids: msgIds, addLabelIds: add, removeLabelIds: remove }, 'me');
      } catch (e) {
        if (isTransientGmailError_(e)) throw e;
        // One unknown ID fails the whole batch: change them one at a time.
        msgIds.forEach(function (id) {
          try {
            Gmail.Users.Messages.modify({ addLabelIds: add, removeLabelIds: remove }, 'me', id);
          } catch (e2) { lost(id, e2); }
        });
      }
    }
    threadIds.forEach(function (id) {
      try {
        Gmail.Users.Threads.modify({ addLabelIds: add, removeLabelIds: remove }, 'me', id);
      } catch (e) { lost(id, e); }
    });
  }
  if (p.trash || p.untrash) {
    var op = p.trash ? 'trash' : 'untrash';
    msgIds.forEach(function (id) {
      if (gone[id]) return;
      try { Gmail.Users.Messages[op]('me', id); } catch (e) { lost(id, e); }
    });
    threadIds.forEach(function (id) {
      if (gone[id]) return;
      try { Gmail.Users.Threads[op]('me', id); } catch (e) { lost(id, e); }
    });
  }
  return { modified: msgIds.length + threadIds.length - missing.length, missing: missing };
}

/**
 * Reads a draft. With expectedMessageId, refuses one that was edited since the
 * backend last saw it (its message ID changes on every edit). Null if gone.
 */
function getDraftChecked_(draftId, expectedMessageId, format) {
  if (!ID_RE.test(String(draftId || ''))) throw new Error('invalid draft id');
  var d;
  try {
    d = Gmail.Users.Drafts.get('me', draftId, { format: format || 'minimal' });
  } catch (e) {
    if (isNotFound_(e)) return null;
    throw e;
  }
  var current = d && d.message && d.message.id;
  if (expectedMessageId && current !== expectedMessageId) {
    throw new Error('the draft was changed in Gmail after it was read; read it again (get_draft) before changing or sending it');
  }
  return d;
}

function performDraftSend_(p) {
  if (!getDraftChecked_(p.draftId, p.draftMessageId)) {
    throw new Error('draft ' + p.draftId + ' is no longer in Gmail (already sent or deleted)');
  }
  var sent = Gmail.Users.Drafts.send({ id: p.draftId }, 'me');
  return { messageId: sent.id, threadId: sent.threadId };
}

function performDraftDelete_(p) {
  if (!getDraftChecked_(p.draftId, p.draftMessageId)) return {}; // already gone
  try {
    Gmail.Users.Drafts.remove('me', p.draftId);
  } catch (e) {
    if (!isNotFound_(e)) throw e;
  }
  return {};
}

/**
 * Replaces a draft's recipients, subject and text, keeping it in its
 * conversation (thread and reply headers) and keeping its attachments unless
 * dropAttachments. Built as a MIME message for the Gmail API, which (unlike
 * GmailDraft.update) keeps the thread.
 */
function performDraftUpdate_(p) {
  var d = getDraftChecked_(p.draftId, p.draftMessageId, 'full');
  if (!d) throw new Error('draft ' + p.draftId + ' is no longer in Gmail (sent or deleted)');
  var msg = d.message;
  var hdr = headerMap_((msg.payload || {}).headers);
  var files = [];
  if (!p.dropAttachments) {
    attachmentParts_(msg, null, null).forEach(function (x, i) {
      if (x.meta.inline && x.meta.contentId && x.meta.mimeType.indexOf('image/') === 0) return; // belonged to the old HTML
      files.push(downloadAttachment_(msg.id, x.meta.partId || '#' + i, ATTACHMENT_MAX_BYTES));
    });
  }
  (p.attachments || []).forEach(function (r) {
    files.push(downloadAttachment_(String(r.messageId || ''), String(r.attachmentId || ''), ATTACHMENT_MAX_BYTES));
  });
  var mime = buildMime_({
    to: p.to, cc: p.cc, bcc: p.bcc, subject: p.subject || '', text: p.body || '', html: p.htmlBody || '',
    inReplyTo: hdr['in-reply-to'] || '', references: hdr['references'] || '', files: files
  });
  var res = Gmail.Users.Drafts.update({
    id: p.draftId,
    message: { raw: Utilities.base64EncodeWebSafe(mime, Utilities.Charset.UTF_8), threadId: msg.threadId }
  }, 'me', p.draftId);
  var m = (res && res.message) || {};
  return { messageId: m.id, threadId: m.threadId || msg.threadId, draftId: (res && res.id) || p.draftId };
}

// ---------------------------------------------------------------------------
// MIME (only for draft edits; GmailApp builds everything else)

function oneLine_(s) {
  return String(s || '').replace(/[\r\n]+/g, ' ');
}

/** RFC 2047 encoded words for a header value that is not plain ASCII. */
function encodeWords_(s) {
  s = oneLine_(s);
  if (/^[\x20-\x7e]*$/.test(s)) return s;
  var chars = Array.from(s);
  var words = [];
  for (var i = 0; i < chars.length; i += 10) {
    words.push('=?UTF-8?B?' + Utilities.base64Encode(chars.slice(i, i + 10).join(''), Utilities.Charset.UTF_8) + '?=');
  }
  return words.join('\r\n ');
}

/** "Name <addr>" with a non-ASCII name gets an encoded name. */
function encodeAddress_(a) {
  a = oneLine_(a).trim();
  if (/^[\x20-\x7e]*$/.test(a)) return a;
  var m = /^"?(.*?)"?\s*<([^<>]+)>$/.exec(a);
  return m ? encodeWords_(m[1]) + ' <' + m[2] + '>' : a;
}

function wrap76_(b64) {
  return b64.replace(/(.{76})/g, '$1\r\n');
}

function mimePart_(headers, content) {
  return { headers: headers, content: content };
}

function multipart_(kind, parts) {
  var boundary = '=_ses_' + Date.now().toString(36) + Math.random().toString(36).slice(2, 12);
  var content = parts.map(function (p) {
    return '--' + boundary + '\r\n' + p.headers.join('\r\n') + '\r\n\r\n' + p.content;
  }).join('\r\n') + '\r\n--' + boundary + '--';
  return mimePart_(['Content-Type: multipart/' + kind + '; boundary="' + boundary + '"'], content);
}

function textPart_(type, text) {
  return mimePart_(['Content-Type: text/' + type + '; charset=UTF-8', 'Content-Transfer-Encoding: base64'],
    wrap76_(Utilities.base64Encode(text, Utilities.Charset.UTF_8)));
}

function filePart_(f) {
  var name = oneLine_(f.filename || 'attachment').replace(/["\\]/g, '_');
  var ascii = /^[\x20-\x7e]*$/.test(name);
  var plain = ascii ? name : name.replace(/[^\x20-\x7e]/g, '_');
  var type = oneLine_(f.mimeType || 'application/octet-stream').replace(/[";\\]/g, '');
  return mimePart_([
    'Content-Type: ' + type + '; name="' + plain + '"',
    'Content-Disposition: attachment; filename="' + plain + '"' + (ascii ? '' : "; filename*=UTF-8''" + encodeURIComponent(name)),
    'Content-Transfer-Encoding: base64'
  ], wrap76_(f.data));
}

/** m: {to, cc, bcc (arrays), subject, text, html, inReplyTo, references, files [{filename, mimeType, data (base64)}]}. */
function buildMime_(m) {
  var lines = [];
  [['To', m.to], ['Cc', m.cc], ['Bcc', m.bcc]].forEach(function (h) {
    if (h[1] && h[1].length) lines.push(h[0] + ': ' + h[1].map(encodeAddress_).join(', '));
  });
  lines.push('Subject: ' + encodeWords_(m.subject));
  if (m.inReplyTo) lines.push('In-Reply-To: ' + oneLine_(m.inReplyTo));
  if (m.references) lines.push('References: ' + oneLine_(m.references));
  lines.push('MIME-Version: 1.0');
  var body = textPart_('plain', m.text || '');
  if (m.html) body = multipart_('alternative', [body, textPart_('html', m.html)]);
  if (m.files && m.files.length) body = multipart_('mixed', [body].concat(m.files.map(filePart_)));
  return lines.concat(body.headers).join('\r\n') + '\r\n\r\n' + body.content;
}

function findReplyTarget_(p) {
  if (p.messageId) {
    var m = null;
    try {
      m = GmailApp.getMessageById(p.messageId);
    } catch (e) {
      if (isTransientGmailError_(e)) throw e;
    }
    if (m) return m;
    if (!p.threadId) throw new Error('reply: message ' + p.messageId + ' was not found in Gmail');
  }
  var thread = null;
  try {
    thread = GmailApp.getThreadById(p.threadId);
  } catch (e) {
    if (isTransientGmailError_(e)) throw e;
  }
  if (!thread) throw new Error('reply: thread ' + p.threadId + ' was not found in Gmail');
  var msgs = thread.getMessages().filter(function (x) { return !x.isDraft(); });
  if (!msgs.length) throw new Error('reply: thread ' + p.threadId + ' has no messages');
  // Reply to the newest message someone else sent, so the reply is not addressed to ourselves.
  var me = String(Gmail.Users.getProfile('me').emailAddress || '').toLowerCase();
  for (var i = msgs.length - 1; i >= 0; i--) {
    if (String(msgs[i].getFrom()).toLowerCase().indexOf(me) === -1) return msgs[i];
  }
  return msgs[msgs.length - 1];
}

// ---------------------------------------------------------------------------
// Incoming mail

function refreshLabelsIfDue_(run) {
  var at = run.state.labelsAt || 0;
  if (Date.now() - at < run.cfg.LABEL_REFRESH_HOURS * 3600000 || timeLeft_(run) < 20000) return;
  var resp = Gmail.Users.Labels.list('me');
  var labels = (resp.labels || [])
    .filter(function (l) { return ID_RE.test(l.id) && l.name; })
    .slice(0, 2000)
    .map(function (l) {
      return { id: l.id, name: String(l.name).slice(0, 500), type: l.type === 'system' ? 'system' : 'user' };
    });
  api_(run, 'post', '/v1/sync/labels', { labels: labels });
  run.state.labelsAt = Date.now();
  persist_(run);
}

function syncMail_(run) {
  var st = run.state;
  if (!st.historyId) {
    var profile = Gmail.Users.getProfile('me');
    st.historyId = String(profile.historyId);
    st.sweep = newSweep_(run.cfg.INITIAL_SYNC_DAYS, 'initial');
    persist_(run);
    console.log('sync: first run for ' + profile.emailAddress + '; importing the last ' +
      run.cfg.INITIAL_SYNC_DAYS + ' days of mail over the next runs');
  }
  if (!readHistory_(run)) {
    persist_(run);
    return;
  }
  drainQueue_(run);
  while (run.state.sweep && run.queue.length < run.cfg.QUEUE_MAX && timeLeft_(run) > 15000 &&
    run.stats.fetched < run.fetchCap) {
    sweepPage_(run);
    drainQueue_(run);
  }
  if (!run.state.sweep) attachmentScanStep_(run);
  run.state.lastOkAt = Date.now();
  persist_(run);
}

function newSweep_(days, kind) {
  var after = Math.floor((Date.now() - days * DAY_MS) / 1000);
  return { kind: kind, q: 'after:' + after + ' -in:drafts -in:chats', pageToken: '', scanned: 0 };
}

function isSkippable_(run, labelIds) {
  return (labelIds || []).some(function (l) { return run.cfg.skip[l]; });
}

function enqueue_(run, ids) {
  var have = {};
  run.queue.forEach(function (id) { have[id] = true; });
  var overflow = false;
  ids.forEach(function (id) {
    if (have[id]) return;
    if (run.queue.length >= run.cfg.QUEUE_MAX) {
      overflow = true;
      return;
    }
    run.queue.push(id);
    have[id] = true;
  });
  if (overflow && !run.state.sweep) {
    // Too much to remember individually; a scan will find whatever was dropped.
    run.state.sweep = newSweep_(recoveryDays_(run), 'catch-up');
  }
}

function recoveryDays_(run) {
  var since = run.state.lastOkAt ? Math.ceil((Date.now() - run.state.lastOkAt) / DAY_MS) + 1 : 7;
  return Math.max(1, Math.min(run.cfg.RECOVERY_SYNC_DAYS_MAX, since));
}

/**
 * Reads Gmail history since the stored historyId: new messages, label changes
 * (read/unread, archive, labels) and deletions. Label changes go straight to the
 * backend; IDs the backend does not have are queued for a full fetch. Returns
 * false if out of time (nothing is committed, the next run re-reads).
 */
function readHistory_(run) {
  var st = run.state;
  var touched = {};
  var order = [];
  var touch = function (msg, deleted) {
    if (!msg || !msg.id) return;
    var t = touched[msg.id];
    if (!t) {
      t = touched[msg.id] = {};
      order.push(msg.id);
    }
    if (deleted) t.deleted = true;
    else if (msg.labelIds) t.labelIds = msg.labelIds;
  };

  var pageToken = '';
  var newest = st.historyId;
  var pages = 0;
  do {
    if (timeLeft_(run) < 15000) return false;
    var resp;
    try {
      var opts = { startHistoryId: st.historyId, maxResults: 500 };
      if (pageToken) opts.pageToken = pageToken;
      resp = Gmail.Users.History.list('me', opts);
    } catch (e) {
      if (isNotFound_(e)) return restartFromNow_(run, 'Gmail history for the stored position has expired');
      throw e;
    }
    (resp.history || []).forEach(function (h) {
      (h.messagesAdded || []).forEach(function (x) { touch(x.message, false); });
      (h.labelsAdded || []).forEach(function (x) { touch(x.message, false); });
      (h.labelsRemoved || []).forEach(function (x) { touch(x.message, false); });
      (h.messagesDeleted || []).forEach(function (x) { touch(x.message, true); });
    });
    if (resp.historyId) newest = String(resp.historyId);
    pageToken = resp.nextPageToken || '';
    pages++;
  } while (pageToken && pages < 20);
  if (pageToken) return restartFromNow_(run, 'more than 10,000 Gmail changes since the last run');

  run.stats.historyChanges = order.length;
  var updates = [];
  var needCheck = [];
  order.forEach(function (id) {
    var t = touched[id];
    if (!ID_RE.test(id)) return;
    if (t.deleted) updates.push({ id: id, deleted: true });
    else if (t.labelIds) updates.push({ id: id, labelIds: cleanLabels_(t.labelIds) });
    else needCheck.push(id);
  });
  for (var i = 0; i < updates.length; i += 500) {
    var res = api_(run, 'post', '/v1/sync/state', { updates: updates.slice(i, i + 500) });
    run.stats.stateUpdated += res.updated || 0;
    enqueue_(run, (res.unknown || []).filter(function (id) {
      return !isSkippable_(run, touched[id] && touched[id].labelIds);
    }));
  }
  if (needCheck.length) {
    var known = api_(run, 'post', '/v1/sync/known', { ids: needCheck.slice(0, 1000) });
    enqueue_(run, known.unknown || []);
  }
  st.historyId = newest;
  persist_(run);
  return true;
}

function restartFromNow_(run, why) {
  var profile = Gmail.Users.getProfile('me');
  var days = recoveryDays_(run);
  run.state.historyId = String(profile.historyId);
  run.state.sweep = newSweep_(days, 'recovery');
  persist_(run);
  console.warn('sync: ' + why + '; re-scanning the last ' + days + ' days (already stored mail is skipped)');
  return true;
}

/** One page of a backfill/recovery scan: list IDs, keep the ones the backend lacks. */
function sweepPage_(run) {
  var sw = run.state.sweep;
  var opts = { q: sw.q, maxResults: 200, includeSpamTrash: false };
  if (sw.pageToken) opts.pageToken = sw.pageToken;
  var resp = Gmail.Users.Messages.list('me', opts);
  var ids = (resp.messages || []).map(function (m) { return m.id; }).filter(function (id) { return ID_RE.test(id); });
  if (ids.length) {
    var known = api_(run, 'post', '/v1/sync/known', { ids: ids });
    enqueue_(run, known.unknown || []);
    sw.scanned += ids.length;
  }
  sw.pageToken = resp.nextPageToken || '';
  if (!sw.pageToken) {
    console.log('sync: ' + sw.kind + ' scan finished (' + sw.scanned + ' messages checked)');
    run.state.sweep = null;
  }
  persist_(run);
}

/** Fetches queued messages, normalizes them and uploads them in bounded batches. */
function drainQueue_(run) {
  var ids = run.queue.slice(0, Math.max(0, run.fetchCap - run.stats.fetched));
  var batch = [];
  var done = [];
  var chars = 0;

  var flush = function () {
    if (batch.length) {
      var res = api_(run, 'post', '/v1/sync/messages', { messages: batch });
      run.stats.inserted += res.inserted || 0;
      run.stats.updated += res.updated || 0;
      run.stats.unchanged += res.unchanged || 0;
      run.stats.rejected += res.rejected || 0;
      (res.results || []).forEach(function (r) {
        if (r.status === 'rejected') console.warn('sync: backend rejected message ' + r.id + ': ' + r.error);
      });
    }
    if (done.length) {
      var gone = {};
      done.forEach(function (id) { gone[id] = true; });
      run.queue = run.queue.filter(function (id) { return !gone[id]; });
      persist_(run);
    }
    batch = [];
    done = [];
    chars = 0;
  };

  for (var i = 0; i < ids.length; i++) {
    if (timeLeft_(run) < 12000) break;
    var id = ids[i];
    var msg;
    try {
      msg = Gmail.Users.Messages.get('me', id, { format: 'full' });
      run.stats.fetched++;
    } catch (e) {
      if (isTransientGmailError_(e)) throw e;
      // Deleted before we got to it, or unreadable: drop it from the queue.
      console.warn('sync: cannot read message ' + id + ' (' + errMsg_(e) + '); skipping');
      run.stats.skipped++;
      done.push(id);
      continue;
    }
    if (isSkippable_(run, msg.labelIds)) {
      run.stats.skipped++;
      done.push(id);
      continue;
    }
    var n = normalizeMessage_(msg, run.cfg);
    var size = (n.bodyText || '').length + (n.bodyHtml || '').length + 4000;
    if (batch.length && (batch.length >= run.cfg.BATCH_MAX_MESSAGES || chars + size > run.cfg.BATCH_MAX_CHARS)) flush();
    batch.push(n);
    done.push(id);
    chars += size;
  }
  flush();
}

/**
 * Sends the Drafts folder to the backend: the list of drafts (cheap: IDs only)
 * whenever Gmail changed or an action ran, at least every 30 minutes, and the
 * content of the drafts the backend asks for (new or edited ones).
 */
function syncDrafts_(run) {
  var st = run.state;
  var stale = !st.draftsAt || Date.now() - st.draftsAt > DRAFTS_REFRESH_MS;
  if (!(stale || st.draftsNeed || run.stats.historyChanges || run.stats.actionsDone) || timeLeft_(run) < 15000) return;
  var refs = [];
  var pageToken = '';
  do {
    var opts = { maxResults: 100 };
    if (pageToken) opts.pageToken = pageToken;
    var resp = Gmail.Users.Drafts.list('me', opts);
    (resp.drafts || []).forEach(function (d) {
      var m = d && d.message;
      if (!m || !ID_RE.test(String(d.id)) || !ID_RE.test(String(m.id))) return;
      refs.push({ id: String(d.id), messageId: String(m.id), threadId: ID_RE.test(String(m.threadId || '')) ? String(m.threadId) : '' });
    });
    pageToken = resp.nextPageToken || '';
  } while (pageToken && refs.length < 500);
  refs = refs.slice(0, 500);
  var fp = sha256Hex_(JSON.stringify(refs)).slice(0, 16);
  if (fp === st.draftsFp && !st.draftsNeed && !stale) return;

  var res;
  try {
    res = api_(run, 'post', '/v1/sync/drafts', { drafts: refs, messages: [] });
  } catch (e) {
    if (!(e instanceof BackendRejectedError && e.status === 404)) throw e;
    console.warn('drafts: the backend does not accept the drafts list yet (update the backend); trying again in 30 minutes');
    st.draftsAt = Date.now();
    st.draftsFp = fp;
    persist_(run);
    return;
  }
  var need = res.need || [];
  var byId = {};
  refs.forEach(function (r) { byId[r.id] = r; });
  var batch = [];
  var chars = 0;
  var done = 0;
  var flush = function () {
    if (!batch.length) return;
    var r = api_(run, 'post', '/v1/sync/drafts', { drafts: refs, messages: batch });
    run.stats.draftsStored += r.stored || 0;
    batch = [];
    chars = 0;
  };
  for (var i = 0; i < need.length && timeLeft_(run) > 12000; i++) {
    var ref = byId[need[i]];
    if (!ref) continue;
    var d;
    try {
      d = Gmail.Users.Drafts.get('me', ref.id, { format: 'full' });
    } catch (e) {
      if (isTransientGmailError_(e)) throw e;
      done++; // deleted meanwhile; the next list drops it
      continue;
    }
    if (!d || !d.message || !ID_RE.test(String(d.message.id))) continue;
    ref.messageId = String(d.message.id); // edited since it was listed: send the newest
    var n = normalizeMessage_(d.message, run.cfg);
    var size = (n.bodyText || '').length + (n.bodyHtml || '').length + 4000;
    if (batch.length && (batch.length >= 10 || chars + size > run.cfg.BATCH_MAX_CHARS)) flush();
    batch.push(n);
    chars += size;
    done++;
  }
  flush();
  st.draftsAt = Date.now();
  st.draftsFp = fp;
  st.draftsNeed = done < need.length;
  persist_(run);
}

// ---------------------------------------------------------------------------
// Normalization (Gmail API message resource → backend JSON)

function cleanLabels_(ids) {
  return (ids || []).filter(function (l) { return ID_RE.test(l); }).slice(0, 100);
}

function clip_(s, max) {
  s = String(s || '');
  return s.length > max ? { text: s.slice(0, max), truncated: true } : { text: s, truncated: false };
}

function headerMap_(headers) {
  var m = {};
  (headers || []).forEach(function (h) {
    var k = String(h.name || '').toLowerCase();
    if (k && !(k in m)) m[k] = String(h.value || '');
  });
  return m;
}

function normalizeMessage_(msg, cfg) {
  var payload = msg.payload || {};
  var hdr = headerMap_(payload.headers);
  var h = function (name) { return clip_(hdr[name] || '', cfg.MAX_HEADER_CHARS).text; };
  var out = {
    id: msg.id,
    threadId: msg.threadId,
    historyId: String(msg.historyId || ''),
    internalDate: Number(msg.internalDate),
    labelIds: cleanLabels_(msg.labelIds),
    snippet: clip_(msg.snippet || '', 1000).text,
    sizeEstimate: Number(msg.sizeEstimate || 0),
    from: h('from'),
    to: h('to'),
    cc: h('cc'),
    bcc: h('bcc'),
    replyTo: h('reply-to'),
    subject: h('subject'),
    dateHeader: h('date'),
    messageIdHeader: h('message-id'),
    inReplyTo: h('in-reply-to'),
    references: h('references'),
    bodyText: null,
    bodyTextTruncated: false,
    bodyHtml: null,
    bodyHtmlTruncated: false,
    attachments: []
  };
  var texts = [];
  var htmls = [];
  out.attachments = attachmentParts_(msg, texts, htmls).map(function (x) { return x.meta; });
  if (texts.length) {
    var t = clip_(texts.join('\n'), cfg.MAX_TEXT_CHARS);
    out.bodyText = t.text;
    out.bodyTextTruncated = t.truncated;
  }
  if (htmls.length) {
    var x = clip_(htmls.join('\n'), cfg.MAX_HTML_CHARS);
    out.bodyHtml = x.text;
    out.bodyHtmlTruncated = x.truncated;
  }
  return out;
}

/**
 * The message's attachment parts in MIME order, as {meta, part}. meta is the
 * metadata sent to the backend; its partId (or "#<position>" when empty) is the
 * attachment's stable ID. With texts/htmls, also collects the readable body.
 */
function attachmentParts_(msg, texts, htmls) {
  var found = [];
  walkParts_(msg.id, msg.payload || {}, texts, htmls, found, 0);
  var seen = {};
  return found.slice(0, 100).map(function (x) {
    if (x.meta.partId && seen[x.meta.partId]) x.meta.partId = ''; // backend keys these by position instead
    seen[x.meta.partId] = true;
    return x;
  });
}

function walkParts_(msgId, part, texts, htmls, atts, depth) {
  if (!part || depth > 20) return;
  var mime = String(part.mimeType || '').toLowerCase();
  var body = part.body || {};
  var filename = String(part.filename || '');
  var ph = headerMap_(part.headers);
  var disposition = (ph['content-disposition'] || '').toLowerCase();

  if (mime.indexOf('multipart/') === 0) {
    (part.parts || []).forEach(function (p) { walkParts_(msgId, p, texts, htmls, atts, depth + 1); });
    return;
  }
  var isText = mime === 'text/plain' || mime === 'text/html';
  if (filename || disposition.indexOf('attachment') === 0 || (body.attachmentId && !isText)) {
    // Metadata only. The attachment content stays in Gmail until someone asks for it.
    atts.push({
      part: part,
      meta: {
        partId: String(part.partId || '').replace(/[^0-9A-Za-z.]/g, '').slice(0, 64),
        filename: filename.slice(0, 500),
        mimeType: mime.slice(0, 200),
        size: Number(body.size || 0),
        attachmentId: String(body.attachmentId || '').slice(0, 4000),
        contentId: (ph['content-id'] || '').replace(/[<>\s]/g, '').slice(0, 900),
        inline: disposition.indexOf('inline') === 0
      }
    });
    return;
  }
  if (isText) {
    if (!texts) return; // metadata only
    try {
      var s = decodePartBody_(msgId, part, charsetOf_(ph['content-type']));
      if (s) (mime === 'text/plain' ? texts : htmls).push(s);
    } catch (e) {
      if (isTransientGmailError_(e)) throw e;
      console.warn('sync: could not decode a ' + mime + ' part of message ' + msgId + ': ' + errMsg_(e));
    }
    return;
  }
  // e.g. message/rfc822 without a filename: include its readable parts.
  (part.parts || []).forEach(function (p) { walkParts_(msgId, p, texts, htmls, atts, depth + 1); });
}

function charsetOf_(contentType) {
  var m = /charset\s*=\s*"?([^";\s]+)"?/i.exec(contentType || '');
  return m ? m[1] : 'UTF-8';
}

function decodePartBody_(msgId, part, charset) {
  var body = part.body || {};
  var data = body.data;
  if (!data && body.attachmentId) {
    // Gmail moves large text bodies out of line; fetch them unless absurdly big.
    if (Number(body.size || 0) > 5000000) return '';
    var att = Gmail.Users.Messages.Attachments.get('me', msgId, body.attachmentId);
    data = att && att.data;
  }
  if (!data || !data.length) return '';
  return bytesToString_(data, charset);
}

/** Accepts the body data as a byte array or as (URL-safe) base64 text. */
function bytesToString_(data, charset) {
  var bytes = data;
  if (typeof data === 'string') {
    var b64 = data.replace(/-/g, '+').replace(/_/g, '/').replace(/\s+/g, '');
    while (b64.length % 4) b64 += '=';
    bytes = Utilities.base64Decode(b64);
  }
  try {
    return Utilities.newBlob(bytes).getDataAsString(charset);
  } catch (e) {
    return Utilities.newBlob(bytes).getDataAsString('UTF-8');
  }
}


// ---------------------------------------------------------------------------
// Gmail attachments & metadata backfill

/** Downloads one attachment (by part ID or "#<position>") as standard base64. */
function downloadAttachment_(messageId, key, maxBytes) {
  if (!ID_RE.test(String(messageId)) || !ATTACHMENT_KEY_RE.test(String(key)) || !(maxBytes > 0)) {
    throw new AttachmentError('bad_request', 'invalid attachment request');
  }
  var found = findAttachmentPart_(getMimeStructure_(messageId), key);
  if (!found) throw new AttachmentError('not_found', 'message ' + messageId + ' has no attachment ' + key);
  var body = found.part.body || {};
  if (Number(body.size || 0) > maxBytes) {
    throw new AttachmentError('too_large', 'attachment is ' + body.size + ' bytes; the limit is ' + maxBytes);
  }
  var data;
  if (body.attachmentId) {
    data = Gmail.Users.Messages.Attachments.get('me', messageId, body.attachmentId).data;
  } else {
    // Small parts can be stored inside the message itself.
    var inMessage = findAttachmentPart_(Gmail.Users.Messages.get('me', messageId, { format: 'full' }), key);
    data = inMessage && inMessage.part.body && inMessage.part.body.data;
  }
  var b64 = toBase64_(data || '');
  var size = base64Bytes_(b64);
  if (size > maxBytes) throw new AttachmentError('too_large', 'attachment is ' + size + ' bytes; the limit is ' + maxBytes);
  return { filename: found.meta.filename, mimeType: found.meta.mimeType, size: size, data: b64 };
}

function findAttachmentPart_(msg, key) {
  var list = attachmentParts_(msg, null, null);
  for (var i = 0; i < list.length; i++) {
    if ((list[i].meta.partId || '#' + i) === key) return list[i];
  }
  return null;
}

/** MIME structure of a message without bodies or attachment data. */
function getMimeStructure_(id) {
  try {
    return Gmail.Users.Messages.get('me', id, { format: 'full', fields: MIME_FIELDS });
  } catch (e) {
    if (!/field/i.test(errMsg_(e)) || isNotFound_(e)) throw e;
    return Gmail.Users.Messages.get('me', id, { format: 'full' }); // partial responses refused: read it all
  }
}


/** Relay mode: downloads a requested attachment and uploads it to the backend. */
function relayAttachment_(run, r) {
  var body;
  try {
    body = downloadAttachment_(String(r.messageId || ''), String(r.attachmentId || ''), Math.min(Number(r.maxBytes) || 0, ATTACHMENT_MAX_BYTES));
    body.ok = true;
  } catch (e) {
    body = { ok: false, error: bridgeErrorInfo_(e) }; // the agent waiting for it gets the reason
  }
  try {
    api_(run, 'post', '/v1/attachments/relay/' + encodeURIComponent(String(r.id || '')), body);
    if (body.ok) run.stats.attachmentsSent++;
  } catch (e) {
    // 404/410: nobody waits for it any more, and the backend has already dropped it.
    if (!(e instanceof BackendRejectedError && (e.status === 404 || e.status === 410))) throw e;
  }
}

/**
 * One slice of startAttachmentBackfill: lists messages with attachments, keeps the
 * ones the backend stores, reads their MIME structure (no bodies, no attachment
 * data) and sends the attachment metadata.
 */
function attachmentScanStep_(run) {
  var sc = run.state.attScan;
  while (sc && timeLeft_(run) > 15000 && run.stats.fetched < run.fetchCap) {
    if (!sc.ids.length) {
      if (sc.listed && !sc.pageToken) {
        console.log('sync: attachment scan finished (' + sc.scanned + ' messages checked, ' + sc.updated + ' updated)');
        run.state.attScan = sc = null;
        break;
      }
      var opts = { q: sc.q, maxResults: 100, includeSpamTrash: false };
      if (sc.pageToken) opts.pageToken = sc.pageToken;
      var resp = Gmail.Users.Messages.list('me', opts);
      var ids = (resp.messages || []).map(function (m) { return m.id; }).filter(function (id) { return ID_RE.test(id); });
      if (ids.length) {
        var unknown = {};
        (api_(run, 'post', '/v1/sync/known', { ids: ids }).unknown || []).forEach(function (id) { unknown[id] = true; });
        sc.ids = ids.filter(function (id) { return !unknown[id]; });
      }
      sc.scanned += ids.length;
      sc.pageToken = resp.nextPageToken || '';
      sc.listed = true;
      persist_(run);
      continue;
    }
    var batch = [];
    var n = 0;
    for (; n < sc.ids.length && batch.length < 20 && timeLeft_(run) > 12000 && run.stats.fetched < run.fetchCap; n++) {
      try {
        var msg = getMimeStructure_(sc.ids[n]);
        run.stats.fetched++;
        batch.push({ id: sc.ids[n], attachments: attachmentParts_(msg, null, null).map(function (x) { return x.meta; }) });
      } catch (e) {
        if (isTransientGmailError_(e)) throw e; // deleted meanwhile otherwise: skip it
      }
    }
    if (batch.length) {
      var res = api_(run, 'post', '/v1/sync/attachments', { messages: batch });
      sc.updated += res.updated || 0;
      run.stats.attachmentMeta += res.updated || 0;
    }
    sc.ids = sc.ids.slice(n); // only after the upload succeeded
    persist_(run);
  }
}

// ---------------------------------------------------------------------------
// Manual Gmail helpers

/** Checks that this account can read Gmail. Read-only; logs no message bodies. */
function testGmailRead() {
  var profile = Gmail.Users.getProfile('me');
  console.log('Gmail API OK: ' + profile.emailAddress + ', ' + profile.messagesTotal + ' messages, historyId ' + profile.historyId);
  console.log('GmailApp OK: ' + GmailApp.getInboxUnreadCount() + ' unread inbox threads');
  var list = Gmail.Users.Messages.list('me', { maxResults: 1, q: '-in:drafts -in:chats' });
  if (!list.messages || !list.messages.length) {
    console.log('No messages to sample.');
    return;
  }
  var cfg = readConfigLenient_();
  var n = normalizeMessage_(Gmail.Users.Messages.get('me', list.messages[0].id, { format: 'full' }), cfg);
  console.log('Newest message ' + n.id + ' (thread ' + n.threadId + ') at ' + new Date(n.internalDate).toISOString() +
    '\n  from: ' + n.from +
    '\n  subject: ' + n.subject +
    '\n  labels: ' + n.labelIds.join(', ') +
    '\n  text body: ' + (n.bodyText === null ? 'none' : n.bodyText.length + ' chars') +
    ', html body: ' + (n.bodyHtml === null ? 'none' : n.bodyHtml.length + ' chars') +
    ', attachments: ' + n.attachments.length);
}

/** Sends one test email to your own address (and nowhere else). */
function testGmailSend() {
  var me = Gmail.Users.getProfile('me').emailAddress;
  var subject = '[Zero-Auth Google Workspace MCP] send test ' + new Date().toISOString();
  var sent = GmailApp.createDraft(me, subject,
    'This test message was sent by testGmailSend() to your own address. You can delete it.').send();
  console.log('Sent a test email to ' + me + ' (message ' + sent.getId() + '). Check your inbox.');
}


/** Imports older mail (BACKFILL_DAYS, default 365) gradually over the next trigger runs. */
function startBackfill() {
  var lock = LockService.getScriptLock();
  if (!lock.tryLock(30000)) throw new Error('A sync run is in progress; try again in a minute.');
  try {
    var run = newRun_(true);
    if (!run.state.historyId) throw new Error('Run runFullSyncNow or install the trigger first.');
    run.state.sweep = newSweep_(run.cfg.BACKFILL_DAYS, 'backfill');
    persist_(run);
    console.log('Backfill of the last ' + run.cfg.BACKFILL_DAYS + ' days scheduled; it continues with each trigger run.');
  } finally {
    lock.releaseLock();
  }
}

/**
 * Refreshes the attachment metadata (names, types, sizes, part IDs) of mail the
 * backend already stores, going back BACKFILL_DAYS (default 365), over the next
 * trigger runs. Reads only the MIME structure: no attachment content, no bodies.
 */
function startAttachmentBackfill() {
  var lock = LockService.getScriptLock();
  if (!lock.tryLock(30000)) throw new Error('A sync run is in progress; try again in a minute.');
  try {
    var run = newRun_(true);
    if (!run.state.historyId) throw new Error('Run runFullSyncNow or install the trigger first.');
    var after = Math.floor((Date.now() - run.cfg.BACKFILL_DAYS * DAY_MS) / 1000);
    run.state.attScan = { q: 'has:attachment after:' + after + ' -in:drafts -in:chats', pageToken: '', listed: false, ids: [], scanned: 0, updated: 0 };
    persist_(run);
    console.log('Attachment metadata backfill of the last ' + run.cfg.BACKFILL_DAYS + ' days scheduled; it continues with each trigger run.');
  } finally {
    lock.releaseLock();
  }
}

