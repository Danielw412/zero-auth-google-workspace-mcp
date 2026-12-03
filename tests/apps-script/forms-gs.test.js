'use strict';
// Unit tests for apps-script/Forms.gs against an in-memory FormApp.
//   node --test tests/apps-script/forms-gs.test.js

const { test } = require('node:test');
const assert = require('node:assert/strict');
const { createRuntime } = require('./gas-env');
const { fakeFormApp } = require('./fake-forms');

function setup() {
  const fa = fakeFormApp();
  const rt = createRuntime({ globals: { FormApp: fa.FormApp } });
  const rpc = (method, params) => JSON.parse(JSON.stringify(rt.ctx.GWS.rpc[method](params, 1 << 20).result));
  return { fa, rt, rpc };
}

const createReq = (title, question, index) => {
  const req = { createItem: { item: { title, questionItem: { question } } } };
  if (index !== undefined) req.createItem.location = { index };
  return req;
};

test('create, then build a quiz with every supported question type', () => {
  const { fa, rpc } = setup();
  const form = rpc('forms.create', { title: 'Cell quiz', description: 'Unit 3', documentTitle: 'Bio quiz' });
  assert.equal(form.title, 'Cell quiz');
  assert.equal(fa.forms.get(form.formId).name, 'Bio quiz');

  const out = rpc('forms.batch_update', { formId: form.formId, requests: [
    { updateSettings: { settings: { quizSettings: { isQuiz: true }, collectEmail: true, confirmationMessage: 'Thanks!' } } },
    createReq('Powerhouse?', { required: true, grading: { pointValue: 2 },
      choiceQuestion: { type: 'RADIO', options: [{ value: 'Mitochondria', correct: true }, { value: 'Nucleus' }] } }),
    createReq('Pick organelles', { choiceQuestion: { type: 'CHECKBOX', options: [{ value: 'Ribosome' }, { value: 'Wall' }] } }),
    createReq('Grade', { choiceQuestion: { type: 'DROP_DOWN', options: ['9', '10'] } }),
    createReq('Name', { textQuestion: {} }),
    createReq('Explain', { textQuestion: { paragraph: true } }),
    createReq('Confidence', { scaleQuestion: { low: 1, high: 10, lowLabel: 'Low', highLabel: 'High' } }),
    createReq('Birthday', { dateQuestion: { includeYear: false } }),
    createReq('Due', { timeQuestion: { duration: true } }),
    { createItem: { item: { title: 'Part 2', pageBreakItem: {} } } },
    { createItem: { item: { title: 'Rate', questionGroupItem: { grid: { columns: { type: 'RADIO', options: [{ value: 'Yes' }, { value: 'No' }] } },
      questions: [{ rowQuestion: { title: 'Labs' } }, { rowQuestion: { title: 'Lectures' } }] } } } },
    createReq('First!', { textQuestion: {} }, 0),
  ] });
  assert.equal(out.replies.length, 12);
  const f = out.form;
  assert.equal(f.isQuiz, true);
  assert.equal(f.collectsEmail, true);
  assert.equal(f.confirmationMessage, 'Thanks!');
  const types = f.items.map((i) => i.type);
  assert.deepEqual(types, ['TEXT', 'MULTIPLE_CHOICE', 'CHECKBOX', 'LIST', 'TEXT', 'PARAGRAPH_TEXT', 'SCALE', 'DATE', 'DURATION',
    'PAGE_BREAK', 'GRID']);
  const mc = f.items[1];
  assert.equal(mc.required, true);
  assert.equal(mc.points, 2);
  assert.deepEqual(mc.choices, [{ value: 'Mitochondria', correct: true }, { value: 'Nucleus' }]);
  assert.deepEqual([f.items[6].low, f.items[6].high, f.items[6].lowLabel], [1, 10, 'Low']);
  assert.deepEqual(f.items[10].rows, ['Labs', 'Lectures']);
  assert.equal(f.items[7].includesYear, false);
});

test('update, move and delete items by index or item ID', () => {
  const { rpc } = setup();
  const form = rpc('forms.create', { title: 'T' });
  const made = rpc('forms.batch_update', { formId: form.formId, requests: [
    createReq('A', { textQuestion: {} }), createReq('B', { choiceQuestion: { options: [{ value: 'x' }] } }), createReq('C', { textQuestion: {} }),
  ] });
  const idB = made.replies[1].createItem.itemId;
  const out = rpc('forms.batch_update', { formId: form.formId, requests: [
    { updateItem: { item: { itemId: idB, title: 'B2', description: 'help', questionItem: { question: { required: true,
      choiceQuestion: { options: [{ value: 'p' }, { value: 'q' }] } } } } } },
    { moveItem: { originalLocation: { index: 2 }, newLocation: { index: 0 } } },
    { deleteItem: { location: { index: 1 } } },
    { updateFormInfo: { info: { title: 'New title', description: 'D' } } },
  ] });
  assert.deepEqual(out.form.items.map((i) => i.title), ['C', 'B2']);
  assert.equal(out.form.items[1].required, true);
  assert.deepEqual(out.form.items[1].choices.map((c) => c.value), ['p', 'q']);
  assert.equal(out.form.title, 'New title');
});

test('bad items change nothing; masks limit updates; a scale may start at 0', () => {
  const { fa, rt, rpc } = setup();
  const form = rpc('forms.create', { title: 'T', description: 'keep me' });
  const f = fa.forms.get(form.formId);
  assert.throws(() => rt.ctx.GWS.rpc['forms.batch_update']({ formId: form.formId, requests: [
    createReq('Empty', { choiceQuestion: { type: 'RADIO', options: [] } })] }), (e) => /at least one option/.test(e.message) && /nothing was changed/.test(e.message));
  assert.equal(f.getItems().length, 0, 'no half-built item');
  const out = rpc('forms.batch_update', { formId: form.formId, requests: [
    { updateFormInfo: { info: { title: 'New', description: 'ignored' }, updateMask: 'title' } },
    createReq('Mood', { scaleQuestion: { low: 0, high: 4 } }),
  ] });
  assert.equal(out.form.title, 'New');
  assert.equal(out.form.description, 'keep me');
  assert.deepEqual([out.form.items[0].low, out.form.items[0].high], [0, 4]);
  assert.throws(() => rt.ctx.GWS.rpc['forms.batch_update']({ formId: form.formId, requests: [
    { updateSettings: { settings: { isQuiz: true }, updateMask: 'isQuiz' } }] }), (e) => /updateMask path isQuiz/.test(e.message));
  // A masked rename with invalid scale bounds changes nothing.
  const itemId = out.form.items[0].itemId;
  assert.throws(() => rt.ctx.GWS.rpc['forms.batch_update']({ formId: form.formId, requests: [
    { updateItem: { item: { itemId, title: 'Renamed', questionItem: { question: { scaleQuestion: { low: 3, high: 2 } } } },
      updateMask: 'title,questionItem.question.scaleQuestion' } }] }), (e) => /nothing was changed/.test(e.message));
  assert.equal(f.getItems()[0].getTitle(), 'Mood');
});

test('a failing request reports what was already applied', () => {
  const { rt, rpc } = setup();
  const form = rpc('forms.create', { title: 'T' });
  assert.throws(() => rt.ctx.GWS.rpc['forms.batch_update']({ formId: form.formId, requests: [
    createReq('ok', { textQuestion: {} }), { deleteItem: { location: { index: 7 } } },
  ] }), (e) => e.code === 'bad_request' && /request 2 failed/.test(e.message) && /requests 1-1 were applied/.test(e.message));
  assert.throws(() => rt.ctx.GWS.rpc['forms.batch_update']({ formId: form.formId, requests: [{ updatePublishSettings: {} }] }),
    (e) => /unsupported request updatePublishSettings/.test(e.message) && /nothing was changed/.test(e.message));
  assert.throws(() => rt.ctx.GWS.rpc['forms.get']({ formId: '1missingformidxxxxxxxxx' }), (e) => e.code === 'not_found');
  assert.throws(() => rt.ctx.GWS.rpc['forms.get']({ formId: '../x' }), (e) => e.code === 'bad_request');
});

test('responses are listed newest first with paging; publish settings change', () => {
  const { fa, rpc } = setup();
  const form = rpc('forms.create', { title: 'Survey' });
  const f = fa.forms.get(form.formId);
  const q = f.addTextItem().setTitle('Favorite cell part');
  const multi = f.addCheckboxItem().setTitle('Labs');
  for (let i = 0; i < 30; i++) {
    f.respond('s' + i + '@school.org', new Date(Date.UTC(2026, 9, 1, 0, i)), [[q, 'Answer ' + i], [multi, ['a', 'b'], 1]]);
  }
  const page = rpc('forms.list_responses', { formId: form.formId, pageSize: 25, offset: 0 });
  assert.equal(page.total, 30);
  assert.equal(page.nextOffset, 25);
  assert.equal(page.responses[0].respondentEmail, 's29@school.org');
  assert.deepEqual(page.responses[0].answers[1], { itemId: multi.getId(), title: 'Labs', response: ['a', 'b'], score: 1 });
  const rest = rpc('forms.list_responses', { formId: form.formId, pageSize: 25, offset: 25 });
  assert.equal(rest.responses.length, 5);
  assert.equal(rest.nextOffset, undefined);
  assert.equal(rpc('forms.get_response', { formId: form.formId, responseId: 'resp3' }).answers[0].response, 'Answer 2');

  const st = rpc('forms.set_publish_settings', { formId: form.formId, isPublished: false, isAcceptingResponses: false });
  assert.equal(st.acceptingResponses, false);
  assert.equal(st.isPublished, false);
  assert.equal(st.responseCount, 30);
});
