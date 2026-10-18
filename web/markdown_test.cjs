const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const src = fs.readFileSync(__dirname + '/static/app.js','utf8');
const escape = src.slice(src.indexOf('const esc ='), src.indexOf('function fmtTokens'));
const renderer = src.slice(src.indexOf('function renderMarkdown(src)'),src.indexOf('// activityRow'));
for (const text of ['hello','#tag','| ordinary text','```python extra','   #tag','| lone |','####### heading']) {
 test('renders without hanging: '+text, () => {
  const output = vm.runInNewContext(escape+renderer+';renderMarkdown('+JSON.stringify(text)+')',{}, {timeout:1000});
  assert.ok(output.includes(text));
 });
}
test('unrecognised markup remains escaped', () => {
 const output = vm.runInNewContext(escape+renderer+';renderMarkdown("| <img src=x onerror=alert(1)>")',{}, {timeout:1000});
 assert.ok(!output.includes('<img'));
});
