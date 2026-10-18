const {test} = require('node:test');
const assert = require('node:assert/strict');
const {dashboard} = require('./test_dom.cjs');

test('overview refreshes history after 15s, preserving chart during live updates', async () => {
  let calls = 0;
  const d = dashboard((path) => path.startsWith('/api/overview') ? {turns: ++calls, tokens: {}, buckets: []} : {sessions: []});
  await d.run('renderOverview()');
  const history = d.app.querySelector('#overview-history');
  const kpi = d.app.querySelector('#overview-live-kpi');
  assert.equal(calls, 1);
  await d.run('renderOverview()');
  assert.equal(calls, 1);
  assert.equal(history.writes, 1, 'unchanged history should not replace chart or live slot');
  assert.equal(d.app.querySelector('#overview-live-kpi'), kpi);
  d.run('state.liveAt = Date.now(); state.live = {chat: {chatId:"chat",state:"running"}}');
  await d.run('renderOverview()');
  assert.equal(history.writes, 1);
  assert.ok(kpi.innerHTML.includes('运行中 1'), 'live count must not use cached history');
  d.advance(16000);
  await d.run('renderOverview()');
  assert.equal(calls, 2);
  assert.equal(history.writes, 2);
});

test('concurrent repaints share requests and empty SSE snapshots stay empty', async () => {
  let overviewCalls = 0, sessionCalls = 0, release;
  const waiting = new Promise((resolve) => { release = resolve; });
  const d = dashboard(async (path) => {
    if (path.startsWith('/api/overview')) { overviewCalls++; await waiting; return {tokens:{},buckets:[]}; }
    sessionCalls++;
    return {sessions: [{chatId:'old', live:{chatId:'old',state:'running'}}]};
  });
  const first = d.run('renderOverview()');
  const second = d.run('renderOverview()');
  release();
  await Promise.all([first, second]);
  assert.equal(overviewCalls, 1);
  assert.equal(sessionCalls, 1);
  d.run('state.liveAt = Date.now(); state.live = {}');
  await d.run('renderOverview()');
  assert.equal(sessionCalls, 1, 'empty SSE must not trigger fallback fetches');
  assert.ok(!d.app.querySelector('#overview-live').innerHTML.includes('old'));
});

test('sessions page caches history while updating live fragments', async () => {
  let calls = 0;
  const d = dashboard(() => { calls++; return {sessions:[{chatId:'past',turns:3}]}; }, '#/sessions');
  d.run('state.liveAt = Date.now(); state.live = {}');
  await d.run('renderSessions()');
  const history = d.app.querySelector('#sessions-history');
  const appWrites = d.app.writes;
  for (let i=0;i<5;i++) await d.run('renderSessions()');
  assert.equal(calls, 1);
  assert.equal(history.writes, 1);
  d.run('state.live = {new:{chatId:"new",state:"running"}}');
  await d.run('renderSessions()');
  assert.equal(d.app.writes, appWrites, 'live changes must not remount the page');
  assert.equal(history.writes, 1);
  assert.ok(d.app.querySelector('#sessions-live').innerHTML.includes('new'));
  d.advance(16000);
  await d.run('renderSessions()');
  assert.equal(calls, 2);
});

test('late requests cannot repaint a different route', async () => {
  let release;
  const waiting = new Promise((resolve) => { release = resolve; });
  const d = dashboard(async () => {await waiting;return {sessions:[]};}, '#/sessions');
  const pending = d.run('renderSessions()');
  d.context.location.hash = '#/events';
  d.app.innerHTML = 'events page';
  release();
  await pending;
  assert.equal(d.app.innerHTML, 'events page');
});

test('failed cached requests can be retried', async () => {
  let attempts = 0;
  const d = dashboard(() => { if (++attempts === 1) throw new Error('offline'); return {sessions:[]}; }, '#/sessions');
  await d.run('renderSessions()');
  await d.run('renderSessions()');
  assert.equal(attempts, 2);
  assert.ok(d.app.querySelector('#sessions-live'));
});

test('a repeated error replaces the page after navigation', async () => {
  const d = dashboard(() => {throw new Error('offline');}, '#/sessions');
  await d.run('renderSessions()');
  d.app.innerHTML = 'another page';
  await d.run('renderSessions()');
  assert.ok(d.app.innerHTML.includes('offline'));
});

test('a failed old time-range request cannot replace the new range', async () => {
  let failOld;
  const waiting = new Promise((resolve, reject) => {failOld = reject;});
  const d = dashboard((path) => path.includes('hours=3') ? waiting : path.includes('hours=24') ? {turns:24,tokens:{},buckets:[]} : {sessions:[]});
  const old = d.run('renderOverview()');
  d.run('state.rangeHours = 24');
  await d.run('renderOverview()');
  failOld(new Error('old range failed'));
  await old;
  assert.ok(d.app.querySelector('#overview-history'));
  assert.ok(!d.app.innerHTML.includes('old range failed'));
});
