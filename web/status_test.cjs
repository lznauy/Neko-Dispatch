const {test} = require('node:test');
const assert = require('node:assert/strict');
const {dashboard} = require('./test_dom.cjs');

test('upstream health cannot overwrite the live stream status', async () => {
  const d=dashboard(()=>({wecomConnected:false,wecomError:'disconnected'}));
  const nodes={'#upstream':{},'#upstream-text':{},'#conn':{},'#conn-text':{},'#updated':{textContent:'waiting'}};
  d.context.nodes=nodes;
  d.run('document.querySelector = selector => nodes[selector]; setConn(true,"实时正常")');
  await d.run('refreshHealth()');
  assert.equal(nodes['#conn-text'].textContent,'实时正常');
  assert.equal(nodes['#upstream-text'].textContent,'企微未连接');
  assert.equal(nodes['#upstream'].className,'conn bad');
  assert.equal(nodes['#updated'].textContent,'waiting','health polling is not a statistics refresh');
});

test('cached repaints and failed requests do not advance data freshness', async () => {
  let fail=false;
  const d=dashboard(()=>{if(fail)throw new Error('offline');return {sessions:[]};});
  const updated={textContent:'waiting'};
  d.context.updated=updated;d.context.app=d.app;
  d.run('document.querySelector = selector => selector==="#updated" ? updated : app');
  await d.run('historyAPI("/api/sessions")');
  assert.match(updated.textContent,/^数据获取于 /);
  updated.textContent='last successful request';
  d.advance(1000);
  await d.run('historyAPI("/api/sessions")');
  assert.equal(updated.textContent,'last successful request');
  d.advance(16000);fail=true;
  await assert.rejects(d.run('historyAPI("/api/sessions")'));
  assert.equal(updated.textContent,'last successful request');
});
