const {test} = require('node:test');
const assert = require('node:assert/strict');
const {dashboard} = require('./test_dom.cjs');

test('deleted snapshots retain historical cards only for chats with turns', async () => {
  const d = dashboard(() => ({sessions: [
    {chatId:'with-history', snapshotState:'missing', turns:2},
    {chatId:'empty-deleted', snapshotState:'missing', turns:0},
    {chatId:'reaped', snapshotState:'present', turns:1},
    {chatId:'mount-offline', snapshotState:'unavailable', turns:0},
  ]}), '#/sessions');
  await d.run('renderSessions()');
  const cards = d.app.querySelector('#sessions-history').innerHTML;
  assert.ok(cards.includes('with-history') && cards.includes('快照缺失'));
  assert.ok(!cards.includes('empty-deleted'));
  assert.ok(cards.includes('reaped') && cards.includes('快照已保存'));
  assert.ok(cards.includes('mount-offline') && cards.includes('快照无法检查'));
});

test('closed process disappears from an open detail view on the next snapshot', () => {
  const d = dashboard(() => ({}), '#/session/chat');
  d.run('state.detail = {chatId:"chat",sessionId:"sid",live:{chatId:"chat",state:"idle",pid:987},turnsList:[]}; state.liveAt = Date.now(); paintDetail(true)');
  assert.ok(d.app.innerHTML.includes('已退出'));
  assert.ok(!d.app.innerHTML.includes('987'));
  assert.ok(d.run('detailChanged({...state.detail, live:null, snapshotState:"missing"})'));
});

test('top bar reports the dashboard stream connection', () => {
  const d = dashboard(() => ({}));
  const nodes = {'#conn':{}, '#conn-text':{}};
  d.context.nodes = nodes;
  d.run('document.querySelector = selector => nodes[selector]; setConn(false, "实时重连中")');
  assert.equal(nodes['#conn-text'].textContent, '实时重连中');
  assert.equal(nodes['#conn'].className, 'conn bad');
  d.run('setConn(true, "实时已连接")');
  assert.equal(nodes['#conn-text'].textContent, '实时已连接');
  assert.equal(nodes['#conn'].className, 'conn ok');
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
