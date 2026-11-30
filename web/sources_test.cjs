const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const {dashboard} = require('./test_dom.cjs');

test('external connection shows the submission endpoint and a missing A2A template stays visible', () => {
  const page = dashboard();
  page.run(fs.readFileSync(__dirname + '/static/sources.js', 'utf8'));
  const submit = page.run("sourceRows([{type:'external',id:'orders',connection:{}}],true,[])[0]");
  assert.equal(submit.summary, 'POST /api/external/orders/executions');
  const trigger = page.run("sourceRows([{type:'a2a',id:'desk',connection:{definitionId:'missing'}}],false,[])[0]");
  assert.equal(trigger.summary, '模板不可用');
});
