/**
 * Zero-Auth Google Workspace MCP — Google Forms module.
 *
 * The Forms REST API cannot be enabled in a default Apps Script project (it has
 * no advanced service), so forms are read and edited with Apps Script's
 * built-in FormApp. Edits accept the Forms REST API batchUpdate request shapes
 * (createItem, updateItem, deleteItem, moveItem, updateFormInfo,
 * updateSettings) and apply them with FormApp.
 *
 * RPC methods: forms.create, forms.get, forms.set_publish_settings,
 * forms.list_responses, forms.get_response, forms.batch_update.
 */

var GWS = (typeof GWS !== 'undefined' && GWS) || {
  services: {},
  actions: {},
  rpc: {},
  defaults: {}
};

var FORMS_MAX_RESPONSES_PAGE = 200;

function formsOpen_(params) {
  var id = String((params && params.formId) || '').trim();
  if (!/^[A-Za-z0-9_-]{10,128}$/.test(id)) throw new BridgeError('bad_request', 'invalid formId');
  try {
    return FormApp.openById(id);
  } catch (e) {
    if (/not ?found|does not exist|no item with the given id|access/i.test(errMsg_(e))) {
      throw new BridgeError('not_found', 'no form with ID ' + id + ' that this account can edit');
    }
    throw e;
  }
}

function formsTry_(fn, fallback) {
  try {
    return fn();
  } catch (e) {
    return fallback;
  }
}

/** Describes a form, its settings and (optionally) its items. */
function formsDescribe_(form, withItems) {
  var out = {
    formId: form.getId(),
    title: form.getTitle(),
    description: form.getDescription(),
    editUrl: form.getEditUrl(),
    responderUrl: form.getPublishedUrl(),
    acceptingResponses: form.isAcceptingResponses(),
    isQuiz: form.isQuiz(),
    collectsEmail: formsTry_(function () { return form.collectsEmail(); }, null),
    confirmationMessage: form.getConfirmationMessage(),
    responseCount: formsTry_(function () { return form.getResponses().length; }, null)
  };
  var published = formsTry_(function () { return typeof form.isPublished === 'function' ? form.isPublished() : null; }, null);
  if (published !== null) out.isPublished = published;
  var dest = formsTry_(function () { return form.getDestinationId(); }, null);
  if (dest) out.linkedSpreadsheetId = dest;
  if (withItems) out.items = form.getItems().map(formsItem_);
  return out;
}

function formsChoices_(choices) {
  return choices.map(function (c) {
    var v = { value: c.getValue() };
    var correct = formsTry_(function () { return c.isCorrectAnswer(); }, false);
    if (correct) v.correct = true;
    return v;
  });
}

function formsItem_(item) {
  var type = String(item.getType());
  var out = { itemId: item.getId(), index: item.getIndex(), type: type, title: item.getTitle() };
  var help = item.getHelpText();
  if (help) out.description = help;
  var typed = null;
  switch (type) {
    case 'MULTIPLE_CHOICE': typed = item.asMultipleChoiceItem(); out.choices = formsChoices_(typed.getChoices()); break;
    case 'CHECKBOX': typed = item.asCheckboxItem(); out.choices = formsChoices_(typed.getChoices()); break;
    case 'LIST': typed = item.asListItem(); out.choices = formsChoices_(typed.getChoices()); break;
    case 'TEXT': typed = item.asTextItem(); break;
    case 'PARAGRAPH_TEXT': typed = item.asParagraphTextItem(); break;
    case 'SCALE':
      typed = item.asScaleItem();
      out.low = typed.getLowerBound(); out.high = typed.getUpperBound();
      out.lowLabel = typed.getLeftLabel(); out.highLabel = typed.getRightLabel();
      break;
    case 'GRID': typed = item.asGridItem(); out.rows = typed.getRows(); out.columns = typed.getColumns(); break;
    case 'CHECKBOX_GRID': typed = item.asCheckboxGridItem(); out.rows = typed.getRows(); out.columns = typed.getColumns(); break;
    case 'DATE': typed = item.asDateItem(); out.includesYear = typed.includesYear(); break;
    case 'DATETIME': typed = item.asDateTimeItem(); out.includesYear = typed.includesYear(); break;
    case 'TIME': typed = item.asTimeItem(); break;
    case 'DURATION': typed = item.asDurationItem(); break;
    case 'PAGE_BREAK': break;
    case 'SECTION_HEADER': break;
  }
  if (typed && typeof typed.isRequired === 'function') out.required = typed.isRequired();
  if (typed && typeof typed.getPoints === 'function') {
    var pts = formsTry_(function () { return typed.getPoints(); }, 0);
    if (pts) out.points = pts;
  }
  return out;
}

function formsResponse_(r) {
  var out = {
    responseId: r.getId(),
    timestamp: r.getTimestamp().toISOString(),
    answers: r.getItemResponses().map(function (ir) {
      var item = ir.getItem();
      var a = { itemId: item.getId(), title: item.getTitle(), response: ir.getResponse() };
      var score = formsTry_(function () { return ir.getScore(); }, null);
      if (score !== null && score !== undefined) a.score = score;
      return a;
    })
  };
  var email = formsTry_(function () { return r.getRespondentEmail(); }, '');
  if (email) out.respondentEmail = email;
  return out;
}

GWS.rpc['forms.create'] = function (params) {
  var title = String(params.title || '').trim();
  if (!title) throw new BridgeError('bad_request', 'title is required');
  var form = FormApp.create(String(params.documentTitle || title));
  form.setTitle(title);
  if (params.description) form.setDescription(String(params.description));
  return { result: formsDescribe_(form, false) };
};

GWS.rpc['forms.get'] = function (params) {
  return { result: formsDescribe_(formsOpen_(params), true) };
};

GWS.rpc['forms.set_publish_settings'] = function (params) {
  var form = formsOpen_(params);
  if (params.isPublished !== undefined && params.isPublished !== null) {
    if (typeof form.setPublished !== 'function') {
      throw new BridgeError('failed', 'this form does not support publishing settings (older forms are always published)');
    }
    form.setPublished(!!params.isPublished);
  }
  if (params.isAcceptingResponses !== undefined && params.isAcceptingResponses !== null) {
    form.setAcceptingResponses(!!params.isAcceptingResponses);
  }
  return { result: formsDescribe_(form, false) };
};

GWS.rpc['forms.list_responses'] = function (params) {
  var form = formsOpen_(params);
  var all = form.getResponses();
  var size = Math.max(1, Math.min(FORMS_MAX_RESPONSES_PAGE, Number(params.pageSize) || 25));
  var offset = Math.max(0, Number(params.offset) || 0);
  // Newest first.
  all.sort(function (a, b) { return b.getTimestamp().getTime() - a.getTimestamp().getTime(); });
  var page = all.slice(offset, offset + size).map(formsResponse_);
  var out = { formId: form.getId(), total: all.length, responses: page };
  if (offset + size < all.length) out.nextOffset = offset + size;
  return { result: out };
};

GWS.rpc['forms.get_response'] = function (params) {
  var form = formsOpen_(params);
  var id = String(params.responseId || '');
  if (!id) throw new BridgeError('bad_request', 'responseId is required');
  var r;
  try {
    r = form.getResponse(id);
  } catch (e) {
    r = null;
  }
  if (!r) throw new BridgeError('not_found', 'no response ' + id + ' in this form');
  return { result: formsResponse_(r) };
};

// ---------------------------------------------------------------------------
// batchUpdate (Forms REST API request shapes applied with FormApp)

function formsItemAt_(form, location, itemId) {
  var items = form.getItems();
  if (itemId !== undefined && itemId !== null && itemId !== '') {
    for (var i = 0; i < items.length; i++) {
      if (String(items[i].getId()) === String(itemId)) return items[i];
    }
    throw new BridgeError('bad_request', 'no item with itemId ' + itemId);
  }
  var idx = location && location.index;
  if (typeof idx !== 'number' || idx < 0 || idx >= items.length || Math.floor(idx) !== idx) {
    throw new BridgeError('bad_request', 'location.index must be between 0 and ' + (items.length - 1));
  }
  return items[idx];
}

function formsSetChoices_(typed, options) {
  var choices = options.map(function (o) {
    var value = typeof o === 'string' ? o : String(o.value || '');
    if (!value && !(o && o.isOther)) throw new BridgeError('bad_request', 'every option needs a value');
    return typed.createChoice(value, !!(o && o.correct));
  }).filter(function (c, i) { return !(options[i] && options[i].isOther); });
  typed.setChoices(choices);
  if (options.some(function (o) { return o && o.isOther; }) && typeof typed.showOtherOption === 'function') {
    typed.showOtherOption(true);
  }
}

function formsNum_(v, fallback) {
  return v === undefined || v === null || v === '' ? fallback : Number(v);
}

/** Checks an item before anything is added, so a bad request changes nothing. */
function formsValidateItem_(item) {
  if (!item || typeof item !== 'object') throw new BridgeError('bad_request', 'createItem.item is required');
  var q = item.questionItem && item.questionItem.question;
  if (q && q.choiceQuestion) {
    var opts = (q.choiceQuestion.options || []).filter(function (o) { return !(o && o.isOther); });
    if (!opts.length) throw new BridgeError('bad_request', 'a choice question needs at least one option');
    opts.forEach(function (o) {
      var v = typeof o === 'string' ? o : (o && o.value);
      if (!v) throw new BridgeError('bad_request', 'every option needs a value');
    });
  }
  if (q && q.scaleQuestion) {
    var lo = formsNum_(q.scaleQuestion.low, 1);
    var hi = formsNum_(q.scaleQuestion.high, 5);
    if (!(lo === 0 || lo === 1) || !(hi >= 2 && hi <= 10) || lo >= hi) {
      throw new BridgeError('bad_request', 'scaleQuestion: low must be 0 or 1 and high 2 to 10');
    }
  }
  if (item.questionGroupItem) {
    var g = item.questionGroupItem;
    if (!(g.questions || []).length || !((g.grid && g.grid.columns && g.grid.columns.options) || []).length) {
      throw new BridgeError('bad_request', 'a grid needs questions (rows) and grid.columns.options');
    }
  }
}

/** Creates a FormApp item from a Forms API Item. Returns the new item. */
function formsCreateItem_(form, item) {
  formsValidateItem_(item);
  var created = null;
  try {
    return formsBuildItem_(form, item, function (it) { created = it; return it; });
  } catch (e) {
    // Do not leave a half-built item behind.
    if (created) formsTry_(function () { form.deleteItem(created); }, null);
    throw e;
  }
}

function formsBuildItem_(form, item, track) {
  var created;
  var q = item.questionItem && item.questionItem.question;
  if (q) {
    if (q.choiceQuestion) {
      var t = q.choiceQuestion.type || 'RADIO';
      created = track(t === 'CHECKBOX' ? form.addCheckboxItem() : t === 'DROP_DOWN' ? form.addListItem() : form.addMultipleChoiceItem());
      formsSetChoices_(created, q.choiceQuestion.options || []);
    } else if (q.textQuestion) {
      created = track(q.textQuestion.paragraph ? form.addParagraphTextItem() : form.addTextItem());
    } else if (q.scaleQuestion) {
      created = track(form.addScaleItem());
      created.setBounds(formsNum_(q.scaleQuestion.low, 1), formsNum_(q.scaleQuestion.high, 5));
      if (q.scaleQuestion.lowLabel || q.scaleQuestion.highLabel) {
        created.setLabels(String(q.scaleQuestion.lowLabel || ''), String(q.scaleQuestion.highLabel || ''));
      }
    } else if (q.dateQuestion) {
      created = track(q.dateQuestion.includeTime ? form.addDateTimeItem() : form.addDateItem());
      if (q.dateQuestion.includeYear === false) created.setIncludesYear(false);
    } else if (q.timeQuestion) {
      created = track(q.timeQuestion.duration ? form.addDurationItem() : form.addTimeItem());
    } else {
      throw new BridgeError('bad_request', 'unsupported question type (supported: choiceQuestion, textQuestion, scaleQuestion, dateQuestion, timeQuestion)');
    }
    if (q.required) created.setRequired(true);
    if (q.grading && typeof created.setPoints === 'function' && q.grading.pointValue) created.setPoints(Number(q.grading.pointValue));
  } else if (item.questionGroupItem && item.questionGroupItem.grid) {
    var grid = item.questionGroupItem;
    created = track(grid.grid.columns && grid.grid.columns.type === 'CHECKBOX' ? form.addCheckboxGridItem() : form.addGridItem());
    created.setRows((grid.questions || []).map(function (qq) { return String((qq.rowQuestion && qq.rowQuestion.title) || ''); }));
    created.setColumns(((grid.grid.columns && grid.grid.columns.options) || []).map(function (o) { return String(o.value || o); }));
  } else if (item.pageBreakItem) {
    created = track(form.addPageBreakItem());
  } else if (item.textItem) {
    created = track(form.addSectionHeaderItem());
  } else {
    throw new BridgeError('bad_request', 'unsupported item (supported: questionItem, questionGroupItem with grid, pageBreakItem, textItem)');
  }
  if (item.title) created.setTitle(String(item.title));
  if (item.description) created.setHelpText(String(item.description));
  return created;
}

function formsTypedItem_(item) {
  var type = String(item.getType());
  var as = {
    MULTIPLE_CHOICE: 'asMultipleChoiceItem', CHECKBOX: 'asCheckboxItem', LIST: 'asListItem', TEXT: 'asTextItem',
    PARAGRAPH_TEXT: 'asParagraphTextItem', SCALE: 'asScaleItem', GRID: 'asGridItem', CHECKBOX_GRID: 'asCheckboxGridItem',
    DATE: 'asDateItem', DATETIME: 'asDateTimeItem', TIME: 'asTimeItem', DURATION: 'asDurationItem',
    PAGE_BREAK: 'asPageBreakItem', SECTION_HEADER: 'asSectionHeaderItem'
  }[type];
  return as ? item[as]() : item;
}

/**
 * Field mask support: with updateMask, only the listed paths change (and an
 * unknown path is refused); without one, every given field changes.
 */
function formsMask_(mask, allowed) {
  if (mask === undefined || mask === null || mask === '') return null;
  var paths = String(mask).split(',').map(function (p) { return p.trim(); }).filter(String);
  paths.forEach(function (p) {
    if (p !== '*' && allowed.indexOf(p) < 0) {
      throw new BridgeError('bad_request', 'updateMask path ' + p + ' is not supported (supported: ' + allowed.join(', ') + ')');
    }
  });
  return paths.indexOf('*') >= 0 ? null : paths;
}

function formsWants_(paths, path, value) {
  return paths ? paths.indexOf(path) >= 0 : value !== undefined;
}

function formsApply_(form, req) {
  var keys = Object.keys(req || {});
  if (keys.length !== 1) throw new BridgeError('bad_request', 'each request needs exactly one request type');
  var kind = keys[0];
  var r = req[kind] || {};
  switch (kind) {
    case 'updateFormInfo': {
      var info = r.info || {};
      var ip = formsMask_(r.updateMask, ['title', 'description']);
      if (formsWants_(ip, 'title', info.title)) form.setTitle(String(info.title || ''));
      if (formsWants_(ip, 'description', info.description)) form.setDescription(String(info.description || ''));
      return { updateFormInfo: {} };
    }
    case 'updateSettings': {
      var st = r.settings || {};
      var quiz = st.quizSettings || {};
      var sp = formsMask_(r.updateMask, ['quizSettings.isQuiz', 'collectEmail', 'acceptingResponses', 'confirmationMessage',
        'limitOneResponsePerUser', 'shuffleQuestions', 'progressBar', 'allowResponseEdits']);
      if (formsWants_(sp, 'quizSettings.isQuiz', quiz.isQuiz)) form.setIsQuiz(!!quiz.isQuiz);
      if (formsWants_(sp, 'collectEmail', st.collectEmail)) form.setCollectEmail(!!st.collectEmail);
      if (formsWants_(sp, 'acceptingResponses', st.acceptingResponses)) form.setAcceptingResponses(!!st.acceptingResponses);
      if (formsWants_(sp, 'confirmationMessage', st.confirmationMessage)) form.setConfirmationMessage(String(st.confirmationMessage || ''));
      if (formsWants_(sp, 'limitOneResponsePerUser', st.limitOneResponsePerUser)) form.setLimitOneResponsePerUser(!!st.limitOneResponsePerUser);
      if (formsWants_(sp, 'shuffleQuestions', st.shuffleQuestions)) form.setShuffleQuestions(!!st.shuffleQuestions);
      if (formsWants_(sp, 'progressBar', st.progressBar)) form.setProgressBar(!!st.progressBar);
      if (formsWants_(sp, 'allowResponseEdits', st.allowResponseEdits)) form.setAllowResponseEdits(!!st.allowResponseEdits);
      return { updateSettings: {} };
    }
    case 'createItem': {
      var created = formsCreateItem_(form, r.item);
      var idx = r.location && r.location.index;
      if (typeof idx === 'number') form.moveItem(created.getIndex(), Math.max(0, Math.min(idx, form.getItems().length - 1)));
      return { createItem: { itemId: created.getId(), index: created.getIndex() } };
    }
    case 'updateItem': {
      var target = formsItemAt_(form, r.location, r.item && r.item.itemId);
      var typed = formsTypedItem_(target);
      var it = r.item || {};
      var qq = (it.questionItem && it.questionItem.question) || {};
      var up = formsMask_(r.updateMask, ['title', 'description', 'questionItem.question.required',
        'questionItem.question.choiceQuestion.options', 'questionItem.question.scaleQuestion']);
      // Check everything first, so a bad value changes nothing.
      if (formsWants_(up, 'questionItem.question.choiceQuestion.options', qq.choiceQuestion && qq.choiceQuestion.options)) {
        if (typeof typed.setChoices !== 'function') throw new BridgeError('bad_request', 'item ' + target.getId() + ' has no choices');
        formsValidateItem_({ questionItem: { question: { choiceQuestion: qq.choiceQuestion || {} } } });
      }
      if (formsWants_(up, 'questionItem.question.scaleQuestion', qq.scaleQuestion)) {
        if (typeof typed.setBounds !== 'function') throw new BridgeError('bad_request', 'item ' + target.getId() + ' is not a scale');
        var sv = qq.scaleQuestion || {};
        formsValidateItem_({ questionItem: { question: { scaleQuestion: {
          low: formsNum_(sv.low, typed.getLowerBound()), high: formsNum_(sv.high, typed.getUpperBound()) } } } });
      }
      if (formsWants_(up, 'title', it.title)) typed.setTitle(String(it.title || ''));
      if (formsWants_(up, 'description', it.description)) typed.setHelpText(String(it.description || ''));
      if (formsWants_(up, 'questionItem.question.required', qq.required) && typeof typed.setRequired === 'function') {
        typed.setRequired(!!qq.required);
      }
      if (formsWants_(up, 'questionItem.question.choiceQuestion.options', qq.choiceQuestion && qq.choiceQuestion.options)) {
        formsSetChoices_(typed, qq.choiceQuestion.options);
      }
      if (formsWants_(up, 'questionItem.question.scaleQuestion', qq.scaleQuestion) && typeof typed.setBounds === 'function') {
        var sq = qq.scaleQuestion || {};
        typed.setBounds(formsNum_(sq.low, typed.getLowerBound()), formsNum_(sq.high, typed.getUpperBound()));
        if (sq.lowLabel !== undefined || sq.highLabel !== undefined) {
          typed.setLabels(String(sq.lowLabel !== undefined ? sq.lowLabel : typed.getLeftLabel()),
            String(sq.highLabel !== undefined ? sq.highLabel : typed.getRightLabel()));
        }
      }
      return { updateItem: { itemId: target.getId() } };
    }
    case 'deleteItem': {
      var del = formsItemAt_(form, r.location, r.itemId);
      var delId = del.getId();
      form.deleteItem(del);
      return { deleteItem: { itemId: delId } };
    }
    case 'moveItem': {
      var mv = formsItemAt_(form, r.originalLocation, r.itemId);
      var to = r.newLocation && r.newLocation.index;
      var count = form.getItems().length;
      if (typeof to !== 'number' || to < 0 || to >= count) throw new BridgeError('bad_request', 'newLocation.index must be between 0 and ' + (count - 1));
      form.moveItem(mv.getIndex(), to);
      return { moveItem: { itemId: mv.getId(), index: to } };
    }
  }
  throw new BridgeError('bad_request', 'unsupported request ' + kind +
    ' (supported: createItem, updateItem, deleteItem, moveItem, updateFormInfo, updateSettings)');
}

GWS.rpc['forms.batch_update'] = function (params) {
  var form = formsOpen_(params);
  var requests = params.requests;
  if (!Array.isArray(requests) || requests.length === 0 || requests.length > 100) {
    throw new BridgeError('bad_request', 'requests must hold 1 to 100 requests');
  }
  var replies = [];
  for (var i = 0; i < requests.length; i++) {
    try {
      replies.push(formsApply_(form, requests[i]));
    } catch (e) {
      // Earlier requests are already applied (FormApp has no transactions).
      // Checks throw BridgeError before anything changes; a failing FormApp
      // setter may leave this request partly applied.
      var checked = e instanceof BridgeError;
      var msg = 'request ' + (i + 1) + ' failed: ' + errMsg_(e) +
        (i > 0 ? ' (requests 1-' + i + ' were applied' : ' (no earlier request was applied') +
        (checked ? '; request ' + (i + 1) + ' changed nothing)' : '; request ' + (i + 1) + ' may be partly applied)');
      if (i === 0 && checked) msg = 'request 1 failed: ' + errMsg_(e) + ' (nothing was changed)';
      throw new BridgeError(e instanceof BridgeError ? e.code : 'failed', msg);
    }
  }
  return { result: { replies: replies, form: formsDescribe_(form, true) } };
};
