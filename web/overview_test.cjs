const {test} = require('node:test');
const assert = require('node:assert/strict');
const {dashboard} = require('./test_dom.cjs');

test('overview refreshes history after 15s, preserving chart during live updates', async () => {
  let calls = 0;
  const d = dashboard((path) => path.startsWith('/api/overview') ? {turns: 1, tokens: {input: ++calls}, buckets: []} : {sessions: []});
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

test('the header timeline alone selects a week within a thirty-day domain', async () => {
  const end = Date.UTC(2026,10,27,12), day = 86400000;
  const paths = [];
  const d = dashboard(path => {
    paths.push(path);
    return path.startsWith('/api/overview') ? {from:new Date(end-7*day).toISOString(),to:new Date(end).toISOString(),buckets:[]} : {sessions:[]};
  });
  await d.run('renderOverview()');
  const html = d.app.innerHTML;
  assert.match(html.slice(0,html.indexOf('</header>')), /id="overview-axis"/);
  assert.doesNotMatch(html,/data-hours|自定义日期|overview-presets/);
  assert.equal(html.match(/id="overview-axis"/g).length,1);
  const axis = d.app.querySelector('#overview-axis');
  assert.equal(axis.domain.from,end-30*day);
  assert.equal(axis.selection.from,end-7*day);
  assert.equal(axis.selection.to,end);
  assert.ok(paths.includes('/api/overview?hours=168'));
  const slider = {dataset:{edge:'from'}};
  axis.onkeydown({target:slider,key:'ArrowLeft',preventDefault(){}});
  await d.run('renderOverview()');
  assert.equal(axis.selection.from,end-7*day-60000);
  assert.ok(paths.includes('/api/overview?from='+(end-7*day-60000)+'&to='+end));
  await d.app.querySelector('#overview-reset').onclick();
  assert.equal(axis.selection.from,end-7*day);
  assert.equal(d.app.querySelector('#overview-reset').hidden,true);
});

test('a brushed range pins exact timestamps and discards a stale selection response', async () => {
  const from = Date.UTC(2026,0,2), to = from + 10800000;
  const paths = [];
  let release;
  const d = dashboard(async path => {
    paths.push(path);
    if (path.includes('sessions')) return {sessions:[]};
    const window = {from:new Date(from).toISOString(),to:new Date(to).toISOString(),buckets:[]};
    if (path.includes('to='+ (to-60000))) {
      await new Promise(resolve => { release = resolve; });
      return {...window,tokens:{input:99}};
    }
    return {...window,tokens:{input:path.includes('from=') ? 12 : 3}};
  });
  d.context.domain = {from,to};
  await d.run('renderOverview()');
  const old = d.run('useOverviewWindow(domain,{from:domain.from,to:domain.to-60000})');
  await d.run('useOverviewWindow(domain,{from:domain.from+60000,to:domain.to})');
  release(); await old;
  const history = d.app.querySelector('#overview-history');
  assert.match(history.innerHTML, /<strong>12<\/strong>/);
  assert.doesNotMatch(history.innerHTML, /近 3h 轮次/);
  d.advance(16000);
  await d.run('renderOverview()');
  assert.equal(paths.filter(p => p === '/api/overview?from='+(from+60000)+'&to='+to).length, 2);
});

test('sessions page caches history while updating live fragments', async () => {
  let calls = 0;
  const d = dashboard(() => { calls++; return {sessions:[{chatId:'past',turns:3}]}; }, '#/sessions');
  d.run('state.liveAt = Date.now(); state.live = {}');
  await d.run('renderSessions()');
  assert.equal(d.app.querySelector('#sessions-live').innerHTML, '');
  assert.equal(d.app.querySelector('#sessions-presence').textContent, '实时 0');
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
  const d = dashboard((path) => path.includes('hours=168') ? waiting : path.includes('from=') ? {turns:24,tokens:{input:24},buckets:[]} : {sessions:[]});
  const old = d.run('renderOverview()');
  await d.run('useOverviewWindow({from:0,to:86400000},{from:60000,to:86400000})');
  failOld(new Error('old range failed'));
  await old;
  assert.ok(d.app.querySelector('#overview-history'));
  assert.equal(d.app.querySelector('#overview-error').textContent,'');
  assert.match(d.app.querySelector('#overview-history').innerHTML, /<strong>24<\/strong>/);
});

test('inventory combines task name, tag and source for both live and historical tasks', async () => {
  const rows = [
    {chatId:'root',card:{key:'root',title:'发布 Alpha',source:'wecom',chatType:'group',sourceTags:{wecomGroupName:'发布 Alpha',wecomChatId:'wrk-room-id'},tags:['发布']}},
    {chatId:'past',card:{key:'past',title:'回顾 Alpha',source:'dashboard',tags:['发布']}},
    {chatId:'other',card:{key:'other',title:'任务 Beta',source:'dashboard',tags:[]}}
  ];
  const d = dashboard(() => ({sessions:rows,threadOwners:{child:'root'}}), '#/sessions');
  d.run('state.liveAt = 1; state.live = {child:{chatId:"child", state:"running"}}');
  await d.run('renderSessions()');
  const change = (id, value, handler) => {
    const el = d.app.querySelector(id);
    el.value = value;
    el[handler]();
  };
  change('#task-name-filter', ' ALPHA ', 'oninput');
  change('#task-tag-filter', '发布', 'onchange');
  const count = () => d.app.querySelector('#sessions-count').textContent;
  assert.equal(count(), 2);
  change('#source-filter', 'wecom', 'onchange');
  assert.equal(count(), 1);
  assert.match(d.app.querySelector('#sessions-live').innerHTML, /session\/child/);
  const live = d.app.querySelector('#sessions-live');
  assert.match(live.innerHTML, /class="card-name" title="发布 Alpha"/);
  assert.doesNotMatch(live.innerHTML, /class="task-tag" title="发布 Alpha"/);
  assert.match(live.innerHTML, /class="task-tag" title="wrk-room-id"/);
  change('#task-tag-filter', 'wrk-room-id', 'onchange');
  assert.equal(count(), 1);
  change('#task-tag-filter', '发布 Alpha', 'onchange');
  assert.equal(count(), 1);
  change('#task-tag-filter', '企微群聊', 'onchange');
  assert.equal(count(), 1);
  change('#task-name-filter', 'Beta', 'oninput');
  assert.equal(count(), 0);
  assert.match(d.app.querySelector('#sessions-history').innerHTML, /没有符合筛选条件/);
});

test('private task cards and details label the sender even with a custom task name', async () => {
  const card = {source:'wecom', chatType:'single', key:'dm', title:'自定义标题', sourceTags:{wecomSenderId:'member-id', wecomSenderName:'小林'}};
  const d = dashboard(() => ({sessions:[{chatId:'dm', card, turns:1}]}), '#/sessions');
  await d.run('renderSessions()');
  const html = d.app.querySelector('#sessions-history').innerHTML;
  for (const view of [html, d.run('cardBadge(knownCard("dm"))')]) {
    assert.match(view, /发起人 ID · member-id/);
    assert.match(view, /发起人 · 小林/);
  }
  const filter = d.app.querySelector('#task-tag-filter');
  filter.value = 'member-id';
  filter.onchange();
  assert.equal(d.app.querySelector('#sessions-count').textContent, 1);
});

test('editing a task shows source tags separately and saves only manual tags', async () => {
  let patch;
  const d = dashboard((_path, options) => {
    if (options?.method === 'PATCH') patch = JSON.parse(options.body);
    return {sessions:[]};
  }, '#/sessions');
  const controls = new Map();
  const dialog = {
    setAttribute() {}, showModal() {},
    querySelector(selector) {
      if (!controls.has(selector)) controls.set(selector, {value:'', focus() {}, select() {}});
      return controls.get(selector);
    },
  };
  d.context.document.createElement = () => dialog;
  d.context.document.body = {append() {}};
  d.context.card = {id:'dm', key:'route', title:'小林', source:'wecom', chatType:'single',
    tags:['跟进'], sourceTags:{wecomSenderName:'小林', wecomSenderId:'u<123>'}};
  d.run('renameCard(card)');
  assert.match(dialog.innerHTML, /自动标签/);
  assert.match(dialog.innerHTML, /手动标签/);
  for (const text of ['企微私聊', '发起人 · 小林', '发起人 ID · u&lt;123&gt;']) {
    assert.ok(dialog.innerHTML.includes('>' + text + '</span>'), text);
  }
  const manual = dialog.querySelector('.tag-list').innerHTML;
  assert.match(manual, /移除标签 跟进/);
  assert.doesNotMatch(manual, /小林|企微私聊|u&lt;123&gt;/);
  dialog.querySelector('#card-tag-input').value = '排期';
  await dialog.querySelector('form').onsubmit({preventDefault() {}});
  assert.deepEqual(patch, {cardId:'dm', tags:['跟进', '排期']});
});

test('idle tasks keep their positions across refreshes and open a restored conversation', async () => {
  const card = (key,title) => ({key,id:key,title,source:'dashboard'});
  const a = card('alpha','Alpha'), b = card('beta','Beta');
  const rows = [{chatId:b.key,card:b},{chatId:a.key,card:a},{chatId:'child',sessionId:'imported',card:b}];
  const d = dashboard(() => ({sessions:rows,threadOwners:{child:b.key}}), '#/sessions');
  await d.run('renderSessions()');
  const section = d.app.querySelector('#sessions-history');
  const first = section.innerHTML;
  assert.match(first, /session\/child/);
  rows.reverse();
  d.advance(16000);
  await d.run('renderSessions()');
  assert.equal(section.innerHTML,first);
});

test('usage plots nonempty periods in time order, with exact totals and a common zero baseline', () => {
  const d = dashboard(() => ({}));
  const start = Date.UTC(2026,0,2), hour = 3600000;
  const bucket = (i,input,output,cached=0) => ({start:new Date(start+i*hour).toISOString(), input, output, cached, turns:1});
  d.context.ov = {to:new Date(start+8*hour).toISOString(),buckets:[
    bucket(0,0,0), bucket(1,0,600), bucket(2,350,100,350), bucket(3,0,0),
    bucket(4,450,0), bucket(5,150,0), bucket(6,0,230), bucket(7,20,0)]};
  const chart = d.run('usageChartData(ov)');
  assert.deepEqual(Array.from(chart.rows, r=>r.total), [600,450,450,150,230,20]);
  assert.equal(chart.rows[1].from.getTime(),start+2*hour);
  assert.equal(chart.rows[0].to.getTime(),start+2*hour);
  assert.equal(chart.rows.at(-1).to.getTime(),start+8*hour);
  assert.equal(chart.ceiling,600);
  d.app.innerHTML = d.run('overviewShell()');
  d.run('drawUsagePlot(document.querySelector("main"),ov,true)');
  const plot = d.app.querySelector('#overview-plot');
  assert.equal((plot.innerHTML.match(/data-column="/g)||[]).length,6);
  assert.match(plot.innerHTML,/--height:75%/);
  assert.match(plot.querySelector('#usage-detail').innerHTML,/峰值/);
  d.run('bindOverviewControls(document.querySelector("main"))');
  plot.onclick({target:{closest:()=>({dataset:{column:'4'}})}});
  assert.match(plot.querySelector('#usage-detail').innerHTML,/<dt>输出<\/dt><dd>230<\/dd>/);
  d.run('drawUsagePlot(document.querySelector("main"),ov,false)');
  assert.doesNotMatch(plot.querySelector('#usage-detail').innerHTML,/峰值/);
  d.context.ov.buckets = [bucket(0,13261,58), bucket(1,13325,13)];
  d.run('drawUsagePlot(document.querySelector("main"),ov,true)');
  for (const value of ['13,319','13,338']) assert.ok(plot.innerHTML.includes('>'+value+'</span>'));
  assert.match(plot.querySelector('#usage-detail').innerHTML,/13,325/);
  d.context.ov.buckets[0].input = 20000;
  d.run('drawUsagePlot(document.querySelector("main"),ov,false)');
  assert.match(plot.querySelector('#usage-detail').innerHTML,/20,000/);
});

test('idle windows distinguish absent and zero-token turns and link previous usage separately', () => {
  const d = dashboard(() => ({}));
  d.context.idle = {turns:0,previousUsage:{id:'a/b',finishedAt:'2026-01-02T12:01:00Z',input:22,output:8}};
  assert.match(d.run('usagePlot(idle,usageChartData(idle))'), /没有已完成轮次.*href="#\/turn\/a%2Fb".*30 token/);
  assert.match(d.run('usagePlot({turns:2},{rows:[]})'), /用量为 0/);
  assert.doesNotMatch(d.run('usagePlot({turns:0},{rows:[]})'), /href=/);
});

test('handling the last failure clears the reminder while the failure metric keeps its history', async () => {
  let pending = 1;
  const d = dashboard(path => path.startsWith('/api/overview') ? {
    from:'2026-12-10T00:00:00Z', to:'2026-12-11T00:00:00Z', failedTurns:4, pendingFailedTurns:pending, buckets:[]
  } : {sessions:[]});
  d.run("visibleMetrics.add('failures')");
  await d.run('renderOverview()');
  const issues = d.app.querySelector('#overview-failures');
  assert.equal(issues.hidden,false);
  assert.match(issues.innerHTML,/pending-failures\/\d+\/\d+.*1 个失败轮次待处理/);
  pending = 0;
  d.advance(16000);
  await d.run('renderOverview()');
  assert.equal(issues.hidden,true);
  assert.match(d.app.querySelector('#overview-history').innerHTML,/failed-turns\/\d+\/\d+.*失败轮次<\/span><strong>4<\/strong>/);
});
