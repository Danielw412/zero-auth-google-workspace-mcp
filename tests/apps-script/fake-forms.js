'use strict';
// A small in-memory FormApp (the parts apps-script/Forms.gs uses).

const crypto = require('crypto');

let nextItemId = 1000;

function makeChoice(value, correct) {
  return { value, correct: !!correct, getValue: () => value, isCorrectAnswer: () => !!correct };
}

class FakeItem {
  constructor(form, type) {
    this.form = form;
    this.type = type;
    this.id = nextItemId++;
    this.title = '';
    this.help = '';
    this.required = false;
    this.choices = [];
    this.other = false;
    this.low = 1;
    this.high = 5;
    this.lowLabel = '';
    this.highLabel = '';
    this.rows = [];
    this.columns = [];
    this.year = true;
    this.points = 0;
  }
  getId() { return this.id; }
  getIndex() { return this.form.items.indexOf(this); }
  getType() { return this.type; }
  getTitle() { return this.title; }
  setTitle(t) { this.title = t; return this; }
  getHelpText() { return this.help; }
  setHelpText(t) { this.help = t; return this; }
  isRequired() { return this.required; }
  setRequired(r) { this.required = r; return this; }
  getChoices() { return this.choices; }
  createChoice(v, c) { return makeChoice(v, c); }
  setChoices(list) { if (!list.length) throw new Error('Choices cannot be empty'); this.choices = list; return this; }
  showOtherOption(b) { this.other = b; return this; }
  getLowerBound() { return this.low; }
  getUpperBound() { return this.high; }
  setBounds(l, h) { if (l > h) throw new Error('Invalid bounds'); this.low = l; this.high = h; return this; }
  getLeftLabel() { return this.lowLabel; }
  getRightLabel() { return this.highLabel; }
  setLabels(l, h) { this.lowLabel = l; this.highLabel = h; return this; }
  getRows() { return this.rows; }
  setRows(r) { this.rows = r; return this; }
  getColumns() { return this.columns; }
  setColumns(c) { this.columns = c; return this; }
  includesYear() { return this.year; }
  setIncludesYear(b) { this.year = b; return this; }
  getPoints() { return this.points; }
  setPoints(p) { this.points = p; return this; }
}
for (const as of ['asMultipleChoiceItem', 'asCheckboxItem', 'asListItem', 'asTextItem', 'asParagraphTextItem', 'asScaleItem',
  'asGridItem', 'asCheckboxGridItem', 'asDateItem', 'asDateTimeItem', 'asTimeItem', 'asDurationItem', 'asPageBreakItem',
  'asSectionHeaderItem']) {
  FakeItem.prototype[as] = function () { return this; };
}

class FakeForm {
  constructor(name) {
    this.id = '1' + crypto.randomBytes(21).toString('hex');
    this.name = name;
    this.title = name;
    this.description = '';
    this.items = [];
    this.responses = [];
    this.accepting = true;
    this.quiz = false;
    this.collect = false;
    this.confirmation = '';
    this.published = true;
    this.settings = {};
  }
  getId() { return this.id; }
  getTitle() { return this.title; }
  setTitle(t) { this.title = t; return this; }
  getDescription() { return this.description; }
  setDescription(d) { this.description = d; return this; }
  getEditUrl() { return 'https://docs.google.com/forms/d/' + this.id + '/edit'; }
  getPublishedUrl() { return 'https://docs.google.com/forms/d/e/pub' + this.id + '/viewform'; }
  isAcceptingResponses() { return this.accepting; }
  setAcceptingResponses(b) { this.accepting = b; return this; }
  isQuiz() { return this.quiz; }
  setIsQuiz(b) { this.quiz = b; return this; }
  collectsEmail() { return this.collect; }
  setCollectEmail(b) { this.collect = b; return this; }
  getConfirmationMessage() { return this.confirmation; }
  setConfirmationMessage(m) { this.confirmation = m; return this; }
  setLimitOneResponsePerUser(b) { this.settings.limitOne = b; return this; }
  setShuffleQuestions(b) { this.settings.shuffle = b; return this; }
  setProgressBar(b) { this.settings.progress = b; return this; }
  setAllowResponseEdits(b) { this.settings.edits = b; return this; }
  isPublished() { return this.published; }
  setPublished(b) { this.published = b; return this; }
  getDestinationId() { throw new Error('No response destination'); }
  getItems() { return this.items.slice(); }
  getResponses() { return this.responses.slice(); }
  getResponse(id) {
    const r = this.responses.find((x) => x.id === id);
    if (!r) throw new Error('Invalid response ID');
    return r;
  }
  deleteItem(item) { this.items.splice(this.items.indexOf(item), 1); }
  moveItem(from, to) {
    const [it] = this.items.splice(from, 1);
    this.items.splice(to, 0, it);
    return it;
  }
  add(type) {
    const it = new FakeItem(this, type);
    this.items.push(it);
    return it;
  }
  addMultipleChoiceItem() { return this.add('MULTIPLE_CHOICE'); }
  addCheckboxItem() { return this.add('CHECKBOX'); }
  addListItem() { return this.add('LIST'); }
  addTextItem() { return this.add('TEXT'); }
  addParagraphTextItem() { return this.add('PARAGRAPH_TEXT'); }
  addScaleItem() { return this.add('SCALE'); }
  addGridItem() { return this.add('GRID'); }
  addCheckboxGridItem() { return this.add('CHECKBOX_GRID'); }
  addDateItem() { return this.add('DATE'); }
  addDateTimeItem() { return this.add('DATETIME'); }
  addTimeItem() { return this.add('TIME'); }
  addDurationItem() { return this.add('DURATION'); }
  addPageBreakItem() { return this.add('PAGE_BREAK'); }
  addSectionHeaderItem() { return this.add('SECTION_HEADER'); }
  /** Test helper: records a response {email, at, answers: [[item, value, score]]}. */
  respond(email, at, answers) {
    const id = 'resp' + (this.responses.length + 1);
    this.responses.push({
      id,
      getId: () => id,
      getTimestamp: () => at,
      getRespondentEmail: () => email,
      getItemResponses: () => answers.map(([item, value, score]) => ({
        getItem: () => item, getResponse: () => value, getScore: () => (score === undefined ? null : score),
      })),
    });
  }
}

function fakeFormApp() {
  const forms = new Map();
  return {
    forms,
    FormApp: {
      create: (name) => {
        const f = new FakeForm(name);
        forms.set(f.id, f);
        return f;
      },
      openById: (id) => {
        if (!forms.has(id)) throw new Error('No item with the given ID could be found, or you do not have permission to access it.');
        return forms.get(id);
      },
    },
  };
}

module.exports = { fakeFormApp };
