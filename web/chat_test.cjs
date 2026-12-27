const {test} = require('node:test');
const assert = require('node:assert/strict');
const {dashboard} = require('./test_dom.cjs');

test('catalog failure preserves the saved model and only enables actionable role choices', () => {
  const d = dashboard();
  d.app.innerHTML = ['chat-role','role-current','role-status','chat-model','model-current','model-default','model-status','chat-send']
    .map(id => '<span id="'+id+'"></span>').join('');
  const panel = d.app;
  const role = panel.querySelector('#chat-role'), model = panel.querySelector('#chat-model');
  role.options = [{value:'', text:'默认 Agent'}];
  role.selectedOptions = role.options;
  role.parentElement = {}; model.parentElement = {};
  panel.classList = {toggle(){}};
  panel.querySelector('#model-status').classList = {toggle(){}};
  panel.roleChoicesReady = true;
  panel.modelError = panel.roleError = '目录读取失败';
  d.context.panel = panel;
  d.run('state.detail={chatId:"one",card:{id:"task"},conversations:[{key:"one"}],modelPreference:"test/saved-model"}; chatThreads.set("task/one",{})');
  d.run('updateRolePicker(panel,state.detail); updateModelPicker(panel,state.detail)');
  assert.equal(role.disabled,true);
  assert.equal(model.disabled,true);
  assert.equal(panel.querySelector('#model-current').textContent,'test/saved-model');
  assert.match(model.innerHTML,/test\/saved-model/);
  assert.equal(panel.querySelector('#chat-send').disabled,false);
  role.options.push({value:'custom', text:'已保存角色'});
  d.run('updateRolePicker(panel,state.detail)');
  assert.equal(role.disabled,false);
  panel.catalog = {active:'test/default', models:[{name:'test/default',model:'default'}]};
  d.run('state.detail.roleModel="role-fixed"; updateModelPicker(panel,state.detail)');
  assert.equal(model.disabled,true);
  assert.equal(panel.querySelector('#model-current').textContent,'role-fixed');
  assert.equal(panel.querySelector('#model-status').textContent,'由角色指定');
  d.run('state.detail.roleModel=""; updateModelPicker(panel,state.detail)');
  assert.equal(model.disabled,false);
});

test('pasted images share the attachment limit and upload with the draft', async () => {
  let upload;
  const d = dashboard((path, options) => { upload = options.body; return {reply:'收到'}; });
  Object.assign(d.context, {File, FormData});
  d.run('state.detail = {chatId:"one",card:{id:"task",key:"one",source:"dashboard"},chatEnabled:true,turnsList:[]}; paintDetail(false)');
  const input = d.app.querySelector('#chat-input');
  const picker = d.app.querySelector('#attach-input');
  const photo = new File(['photo'], 'photo.png', {type:'image/png'});
  const item = {kind:'file',type:photo.type,getAsFile:()=>photo};
  const paste = (files, items, text = '') => {
    let handled = false;
    input.onpaste({clipboardData:{files,items,getData:()=>text},preventDefault(){handled=true;}});
    return handled;
  };
  picker.files = [new File(['notes'], 'notes.txt')]; picker.onchange();
  assert.equal(paste([], [], '普通文本'),false);
  assert.equal(paste([photo], [item]),true);
  assert.equal(paste([], [item], '配图说明'),false);
  assert.equal(paste(Array(6).fill(photo), []),true);
  assert.match(d.app.querySelector('#attach-status').textContent,/最多发送 8 个附件/);
  input.value = '配图说明';
  await d.app.querySelector('#chat-form').onsubmit({preventDefault(){}});
  assert.equal(upload.get('text'),'配图说明');
  assert.deepEqual(upload.getAll('files').map(f=>f.name),['notes.txt','photo.png','photo.png']);
});

test('card chat survives SSE repaints and routes a late response to its own chat', async () => {
  let finish;
  const requests = [];
  const d = dashboard((path, options) => {
    requests.push([path, options.method, JSON.parse(options.body).text]);
    return new Promise(resolve => { finish = resolve; });
  }, '#/session/one');
  const show = chat => {
    d.context.selected = chat;
    d.run('state.detail = {chatId:selected,chatEnabled:true,turnsList:[]}; paintDetail(true)');
  };
  show('one');
  const input = d.app.querySelector('#chat-input');
  input.value = '第一条';
  input.oninput();
  show('one');
  assert.equal(d.app.querySelector('#chat-input'), input);
  assert.equal(input.value, '第一条');
  const submit = d.app.querySelector('#chat-form').onsubmit;
  const sending = submit({preventDefault() {}});
  await submit({preventDefault() {}});
  assert.equal(d.app.querySelector('#chat-send').disabled, true);
  show('two');
  await Promise.resolve();
  finish({reply:'第一条的答案'});
  await sending;
  assert.match(d.app.querySelector('#chat-log').innerHTML, /暂无对话记录/);
  show('one');
  assert.match(d.app.querySelector('#chat-log').innerHTML, /第一条的答案/);
  assert.deepEqual(requests, [['/api/sessions/one/messages', 'POST', '第一条']]);
});

test('manual conversations on the same card retain separate drafts and group cards offer no context switch', () => {
  const d = dashboard(() => ({}));
  const select = (key, source) => {
    d.context.key = key;
    d.context.source = source;
    d.run('state.detail = {chatId:key,card:{id:"fixed",key:"root",title:"A",source},cardManagement:true,chatEnabled:true,conversations:[{key:"root",title:"原对话"},{key:"child",title:"新对话"}]}; paintDetail(false)');
  };
  select('root', 'dashboard');
  const input = d.app.querySelector('#chat-input');
  input.value = '未发送'; input.oninput();
  select('child', 'dashboard');
  assert.equal(d.app.querySelector('#chat-input').value, '');
  assert.ok(d.app.querySelector('#new-conversation'));
  select('root', 'dashboard');
  assert.equal(d.app.querySelector('#chat-input').value, '未发送');
  select('group', 'wecom');
  assert.equal(d.app.querySelector('#new-conversation'), null);
  assert.ok(d.app.querySelector('#delete-card'));
});

test('ticket events show independent execution and notification states, with retry for writable active sources', () => {
  const d = dashboard(() => ({}));
  const detail = {cardManagement:true,externalEnabled:true,executions:[{id:'abc',event_id:'<opened>',status:'completed',delivery:'failed',turn_id:'run'}]};
  d.context.detail = detail;
  const panel = () => d.run('executionPanel(detail)');
  assert.match(panel(), /已完成 · 投递失败/);
  assert.match(panel(), /data-redeliver="abc"/);
  assert.match(panel(), /&lt;opened&gt;/);
  assert.match(panel(), /#\/turn\/run/);
  detail.externalEnabled = false;
  assert.doesNotMatch(panel(), /data-redeliver/);
  detail.externalEnabled = true;
  detail.cardManagement = false;
  assert.doesNotMatch(panel(), /data-redeliver/);
});

test('create and delete remain visible in read-only mode and become actionable for writers', async () => {
  for (const writable of [false, true]) {
    const access = {cardManagement:writable, cardWriteHint:writable ? '' : '当前为只读模式'};
    const d = dashboard(() => ({sessions:[], ...access}), '#/sessions');
    await d.run('renderSessions()');
    const header = d.app.querySelector('#sessions-heading');
    assert.ok(header.querySelector('#new-card'));
    assert.equal(typeof header.querySelector('#new-card').onclick === 'function', writable);
    assert.equal(/id="new-card" disabled/.test(header.innerHTML), !writable);
    assert.equal(header.innerHTML.includes('当前为只读模式'), !writable);

    d.context.detail = {chatId:'one', card:{id:'one', title:'排查', source:'dashboard'}, ...access};
    d.run('state.detail = detail; paintDetail(false)');
    assert.ok(d.app.querySelector('#delete-card'));
    assert.equal(typeof d.app.querySelector('#delete-card').onclick === 'function', writable);
    assert.equal(/id="delete-card" disabled/.test(d.app.innerHTML), !writable);
    assert.equal(d.app.innerHTML.includes('当前为只读模式'), !writable);
  }
});

test('submitting another turn appends it and reconciles recorded replies by ID', async () => {
  let n = 1;
  const d = dashboard((path, options) => {
    if (options.method === 'POST') return {reply:'答：' + JSON.parse(options.body).text, turnId:'sid/run' + (++n)};
    const id = path.includes('through=sid%2Frun3') ? 3 : 1;
    const turns = id === 1 ? [{id:'sid/run1',finishedAt:100,userInput:'首次提问',assistantReply:'首次回复'}]
      : [{id:'sid/run3',finishedAt:300,userInput:'新问题',assistantReply:'答：新问题'},
         {id:'sid/run2',finishedAt:200,userInput:'旧问题',assistantReply:'答：旧问题'}];
    return {turns, next:''};
  });
  d.run('state.detail = {chatId:"one",chatEnabled:true,turnsList:[{id:"sid/run1"}],turnTotal:1}; paintDetail(false)');
  await new Promise(resolve => setImmediate(resolve));
  const input = d.app.querySelector('#chat-input');
  const send = d.app.querySelector('#chat-form').onsubmit;
  input.value = '旧问题';
  await send({preventDefault() {}});
  input.value = '新问题';
  const next = send({preventDefault() {}});
  const log = d.app.querySelector('#chat-log');
  assert.match(log.innerHTML, /首次回复[\s\S]*答：旧问题/);
  assert.match(log.innerHTML, /新问题/);
  await next;
  assert.match(log.innerHTML, /答：新问题/);
  const panels = d.app.querySelector('#detail-panels').innerHTML;
  assert.match(panels, /#\/turn\/sid%2Frun1/);
  d.run('state.detail = {chatId:"one",chatEnabled:true,turnsList:[{id:"sid/run3"}],turnTotal:3}; paintDetail(true)');
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(log.innerHTML.match(/答：新问题/g).length, 1);
  assert.match(log.innerHTML, /首次回复[\s\S]*答：旧问题[\s\S]*答：新问题/);
});

test('an active turn shows only its own activities, including before its first tool', () => {
  const d = dashboard(() => ({}));
  d.context.live = {state:'running',current:{phase:'thinking'},last:{activities:[{kind:'tool',name:'old'}]}};
  const feed = () => d.run('feedHTML(live, [{activities:[{name:"stale",kind:"tool"}]}])');
  assert.doesNotMatch(feed(), /stale|old/);
  d.context.live.current.activities = [{kind:'tool',name:'read',inProgress:true,durationMs:0}];
  assert.match(feed(), /read/);
  assert.match(feed(), /执行中/);
  d.context.live.current.activities[0].inProgress = false;
  assert.match(feed(), /0ms/);
  assert.doesNotMatch(feed(), /执行中/);
});

test('read-only chat automatically loads the whole conversation and keeps attachment links', async () => {
  const requests = [];
  const d = dashboard(path => {
    requests.push(path);
    if (path.includes('before=')) return {turns:[{id:'sid/old',finishedAt:1,userInput:'最早的问题',attachments:['报告.pdf']}]};
    return {turns:[{id:'sid/latest',finishedAt:3,assistantReply:'最近的回答'},
      {id:'sid/missing',finishedAt:2}],next:'sid/missing'};
  });
  d.run('state.detail = {chatId:"one",turnTotal:3,turnsList:[{id:"sid/latest"}]}; paintDetail(false); paintDetail(true)');
  await new Promise(resolve => setImmediate(resolve));
  d.run('paintDetail(true)');
  const log = d.app.querySelector('#chat-log').innerHTML;
  assert.match(log, /最早的问题[\s\S]*sid%2Fold\/attachments\/0[\s\S]*本轮没有录制对话内容[\s\S]*最近的回答/);
  assert.match(log, /查看第 1 轮详情[\s\S]*查看第 2 轮详情[\s\S]*查看第 3 轮详情/);
  assert.deepEqual(requests, ['/api/sessions/one/messages?through=sid%2Flatest','/api/sessions/one/messages?before=sid%2Fmissing']);
  assert.equal(d.app.querySelector('#chat-form'), null);
});

test('round metadata uses local start time with a finish-time fallback and handles unrecorded requests', () => {
  const d = dashboard(() => ({}));
  d.context.turn = {id:'s/r',number:3,startedAt:1000,finishedAt:2000,userInput:'question',assistantReply:'answer'};
  const render = () => d.run('chatTurnHTML(turn, false)');
  assert.match(render(), /href="#\/turn\/s%2Fr" aria-label="查看第 3 轮详情"/);
  assert.match(render(), /datetime="1970-01-01T00:00:01.000Z" title="开始时间 /);
  delete d.context.turn.startedAt;
  assert.match(render(), /datetime="1970-01-01T00:00:02.000Z" title="结束时间 /);
  d.context.turn = {userInput:'新请求'};
  const preview = d.run('chatTurnHTML(turn, true)');
  assert.match(preview, /用户[\s\S]*新请求[\s\S]*id="chat-preview-text"[\s\S]*等待回复/);
  assert.doesNotMatch(preview, /<time|href="#\/turn/);
});

test('streamed replies preserve split UTF-8, ordered previews and authoritative completion', async () => {
  const d = dashboard(() => ({}));
  d.context.TextDecoder = TextDecoder;
  const input = [
    {type:'preview', edits:[{id:'m', text:'你好'}]},
    {type:'preview', edits:[{id:'m', text:'', replace:true}]},
    {type:'result', reply:'最终答案'},
  ].map(JSON.stringify).join('\n');
  const bytes = new TextEncoder().encode(input);
  d.context.response = new Response(new ReadableStream({start(controller) {
    for (const byte of bytes) controller.enqueue(Uint8Array.of(byte));
    controller.close();
  }}), {headers:{'content-type':'application/x-ndjson'}});
  const edits = [];
  d.context.collect = batch => edits.push(...batch);
  assert.equal((await d.run('readChatReply(response, collect)')).reply, '最终答案');
  assert.deepEqual(edits.map(e => e.text), ['你好','']);
  d.context.response = new Response('{"type":"preview","edits":[]}\n', {headers:{'content-type':'application/x-ndjson'}});
  await assert.rejects(d.run('readChatReply(response, collect)'), /中断/);
});

test('polling updates a newly bound workspace while the detail page stays open', async () => {
  const detail = {chatId:'task',card:{id:'stable',key:'task',source:'dashboard'},workspacePath:'/old',turnsList:[]};
  const d = dashboard(() => ({...detail, workspacePath:'/projects/demo',
    card:{...detail.card,workspace:{id:'project',name:'项目',path:'/projects/demo'}}}), '#/session/task');
  d.context.initial = detail;
  d.run('state.detailChat = "task"; state.detail = initial; paintDetail(false)');
  await d.run('refreshDetail()');
  assert.match(d.app.innerHTML, /#\/workspaces\/project/);
});

test('chat Enter sends once, ignores Shift+Enter and respects IME confirmation', () => {
  const d = dashboard();
  d.run('state.detail = {chatId:"one",chatEnabled:true,turnsList:[]}; paintDetail(true)');
  const input = d.app.querySelector('#chat-input');
  let sent = 0;
  input.form = {requestSubmit() { sent++; }};
  const pressEnter = (options = {}) => {
    let prevented = false;
    input.onkeydown({key:'Enter', ...options, preventDefault() { prevented = true; }});
    return prevented;
  };
  input.setRangeText = (text, start, end, mode) => {
    assert.deepEqual([text, start, end, mode], ['\n', 1, 2, 'end']);
    input.value = input.value.slice(0, start) + text + input.value.slice(end);
  };
  for (const modifier of ['ctrlKey', 'metaKey']) {
    input.value = '甲乙丙';
    input.selectionStart = 1;
    input.selectionEnd = 2;
    assert.equal(pressEnter({[modifier]:true}), true);
    assert.equal(input.value, '甲\n丙');
  }
  assert.equal(pressEnter(), true);
  assert.equal(pressEnter({repeat:true}), true);
  input.value = "草稿";
  assert.equal(pressEnter({shiftKey:true}), true);
  assert.equal(input.value, "草稿");
  assert.equal(pressEnter({isComposing:true}), false);
  assert.equal(pressEnter({keyCode:229}), false);
  assert.equal(sent, 1);
});

test('a main tool clears the visible preview and subsequent answer streams normally', async () => {
  const d = dashboard(() => ({}));
  d.run('state.detail = {chatId:"one",chatEnabled:true,turnsList:[]}; paintDetail(false)');
  d.context.play = async (_response, preview) => {
    const value = () => d.app.querySelector('#chat-preview-text').textContent;
    preview([{id:'intro', text:'先检查配置'}]);
    assert.equal(value(), '先检查配置');
    preview([{reset:true}]);
    assert.equal(d.app.querySelector('#chat-preview').hidden, true);
    preview([{id:'answer', text:'检查完成'}]);
    assert.equal(value(), '检查完成');
    return {reply:'最终结论'};
  };
  d.run('readChatReply = play');
  d.app.querySelector('#chat-input').value = '检查配置';
  await d.app.querySelector('#chat-form').onsubmit({preventDefault() {}});
  assert.match(d.app.querySelector('#chat-log').innerHTML, /最终结论/);
  assert.doesNotMatch(d.app.querySelector('#chat-log').innerHTML, /先检查配置/);
});

test('a completed reply with tool errors has no retry action', async () => {
  const d = dashboard(() => ({reply:'最终结论', isError:false, toolErrors:2}));
  d.run('state.detail={chatId:"one",chatEnabled:true,turnsList:[]}; paintDetail(false)');
  d.app.querySelector('#chat-input').value = '检查配置';
  await d.app.querySelector('#chat-form').onsubmit({preventDefault(){}});
  const log = d.app.querySelector('#chat-log').innerHTML;
  assert.match(log, /最终结论/);
  assert.doesNotMatch(log, /重试此消息|执行失败/);
});

test('retry sends the failed input once and preserves the current draft', async () => {
  const messages = [];
  const d = dashboard((path, options) => {
    messages.push(JSON.parse(options.body).text);
    return {reply:'错误', isError:true};
  });
  d.run('state.detail={chatId:"one",chatEnabled:true,turnsList:[]}; paintDetail(false)');
  const input = d.app.querySelector('#chat-input');
  input.value = '第一次';
  await d.app.querySelector('#chat-form').onsubmit({preventDefault(){}});
  assert.match(d.app.querySelector('#chat-log').innerHTML, /重试此消息/);
  input.value = '下一条';
  input.oninput();
  await d.run('const thread=chatThreads.get("one"); Promise.all([thread.retry(thread.local[0]),thread.retry(thread.local[0])])');
  assert.deepEqual(messages,['第一次','第一次']);
  assert.equal(input.value,'下一条');
});

test('conversation tabs track unseen completions independently across reloads', () => {
  const saved = new Map();
  const open = () => {
    const d = dashboard();
    d.context.localStorage = {getItem:key=>saved.get(key), setItem:(key,value)=>saved.set(key,value)};
    d.run('state.detail={chatId:"one",card:{id:"task",source:"dashboard"},conversations:[{key:"one"},{key:"two"}],conversationCompletions:{one:1,two:2}}');
    return d;
  };
  const nav = d => d.run('conversationNavigation(state.detail)');
  const d = open();
  assert.match(nav(d), /conversation-tab unread/);
  d.context.document.hidden = true;
  d.run('markConversationSeen("task/two",2)');
  assert.match(nav(d), /conversation-tab unread/);
  d.context.document.hidden = false;
  d.run('markConversationSeen("task/two",2)');
  const reopened = open();
  assert.doesNotMatch(nav(reopened), /conversation-tab unread/);
  reopened.run('state.detail.conversationCompletions.two=3');
  assert.match(nav(reopened), /conversation-tab unread/);
});

test('recorded image uploads offer a preview on demand and keep user-authored markers', () => {
  const d = dashboard();
  for (const fileRef of ['attachments-123/02-notes.txt', '/home/user/.nekodispatch/attachments/s/attachments-123/02-notes.txt']) {
    d.context.turn = {id:'s/r', userInput:`解释 [Image #1]\n\n图片 1：image.png\n文件："${fileRef}"\n\n[Image #1]`, attachments:['image.png','notes.txt']};
    const html = d.run('chatTurnHTML(turn,false)');
    assert.doesNotMatch(html, /<img|\?preview=1/);
    assert.match(html, /href="\/api\/turns\/s%2Fr\/attachments\/0" data-image-preview/);
    assert.doesNotMatch(html, /attachments\/1" data-image-preview/);
    assert.equal(html.match(/\[Image #1\]/g).length,1);
    assert.doesNotMatch(html, /图片 1：|文件：|attachments\/1\?preview/);
    assert.match(html,/download="image.png"/);
  }
});

test('retrying a recorded upload restores the original file and omits recording markers', async () => {
  const d = dashboard();
  const requests = [];
  let missing = true, message;
  Object.assign(d.context, {File, FormData, fetch:async (path, options) => {
    requests.push(path);
    if (path.endsWith('/attachments/0')) return missing
      ? {ok:false,json:async()=>({error:'原附件已移走'})}
      : {ok:true,blob:async()=>new Blob(['original bytes'])};
    message = options.body;
    return {ok:true,json:async()=>({reply:'收到'})};
  }});
  let notice;
  d.context.window.alert = text => { notice = text; };
  d.run('state.detail={chatId:"one",card:{id:"task",source:"dashboard"},chatEnabled:true}; paintDetail(false)');
  d.context.failed = {id:'s/r',isError:true,userInput:'看看这是什么？\n\n图片 1：image.png\n\n[Image #1]',attachments:['image.png']};
  d.run('const thread=chatThreads.get("task/one"); thread.history.set(failed.id,failed); repaintChat("task/one")');
  assert.match(d.app.querySelector('#chat-log').innerHTML,/重试此消息/);
  await d.run('thread.retry(failed)');
  assert.match(notice,/重试未发送/);
  assert.equal(requests.length,1);
  missing = false;
  await d.run('Promise.all([thread.retry(failed),thread.retry(failed)])');
  assert.deepEqual(requests,['/api/turns/s%2Fr/attachments/0','/api/turns/s%2Fr/attachments/0','/api/sessions/one/messages']);
  assert.equal(message.get('text'),'看看这是什么？');
  assert.equal(message.get('files').name,'image.png');
  assert.equal(await message.get('files').text(),'original bytes');
});

test('dragging tabs persists per task and ignores removed conversations', () => {
  const saved = new Map();
  function mount(card, keys) {
    const d = dashboard();
    const tabs = d.context.document.createElement('div');
    d.context.localStorage = {getItem:key=>saved.get(key), setItem:(key,value)=>saved.set(key,value)};
    d.context.Node = {DOCUMENT_POSITION_FOLLOWING:4};
    for (const key of keys) {
      const tab = d.context.document.createElement('span');
      tab.dataset.key = key;
      tab.classList = {add(){}, remove(){}};
      tab.scrollIntoView = () => {};
      tab.compareDocumentPosition = other => tabs.children.indexOf(tab) < tabs.children.indexOf(other) ? 4 : 2;
      tabs.insertBefore(tab, null);
    }
    d.context.tabs = tabs;
    d.context.card = card;
    d.run('bindConversationOrder(tabs,card)');
    return tabs;
  }
  const order = tabs => tabs.children.map(tab => tab.dataset.key).join('');
  const tabs = mount('task', 'abc');
  function drag(from, to) {
    const link = {parentElement:tabs.children[from]};
    const event = {dataTransfer:{},target:{closest:()=>tabs.children[to]},preventDefault(){}};
    tabs.ondragstart({target:{closest:()=>link},dataTransfer:{clearData(){},setData(){}}});
    tabs.ondragover(event);
    tabs.ondrop(event);
  }
  drag(0,2);
  assert.equal(order(tabs),'bca');
  drag(1,0);
  assert.equal(order(tabs),'cba');
  assert.equal(order(mount('task','acd')),'cad');
  assert.equal(order(mount('other','abc')),'abc');
});

test('retry stays beside the error label even when the saved error has no text', () => {
  const d = dashboard();
  for (const failure of [{isError:true}, {isError:true, error:'HTTP 402'}, {requestError:'offline', partial:'部分内容'}]) {
    d.context.turn = {userInput:'问题', ...failure};
    const html = d.run('chatTurnHTML(turn,false,true)');
    assert.match(html, /class="chat-role">(?:执行失败|请求未完成)<button type="button" class="chat-retry"/);
    assert.equal(html.match(/class="chat-retry"/g).length, 1);
  }
});

test('stop targets the active dashboard turn once and leaves the draft intact', async () => {
  const calls = [];
  const d = dashboard((path, options) => {
    calls.push([path,JSON.parse(options.body)]);
    return {};
  });
  d.run('state.detail={chatId:"one",card:{id:"task",source:"dashboard"},chatEnabled:true,turnsList:[]}; paintDetail(false)');
  const stop = d.app.querySelector('#chat-stop');
  const send = d.app.querySelector('#chat-send');
  const input = d.app.querySelector('#chat-input');
  assert.equal(stop.hidden,true);
  input.value = '保留草稿';
  input.oninput();
  d.run('state.detail.live={state:"running",current:{userUuid:"u",run_id:"r",interruptible:true}};paintDetail(true)');
  assert.equal(stop.hidden,false);
  assert.equal(send.hidden,true);
  await Promise.all([stop.onclick(),stop.onclick()]);
  assert.equal(stop.disabled,true);
  assert.deepEqual(calls,[['/api/sessions/one/interrupt',{cardId:'task',userUuid:'u',runId:'r'}]]);
  d.run('state.detail.live=null;paintDetail(true)');
  assert.equal(stop.hidden,true);
  assert.equal(send.hidden,false);
  assert.equal(input.value,'保留草稿');
});

test('cancelled chat shows the streamed text and a stopped label',async () => {
  const d = dashboard(()=>({}));
  d.run('state.detail={chatId:"one",chatEnabled:true,turnsList:[]};paintDetail(false)');
  d.context.play = async (_, preview) => {
    preview([{id:'a',text:'已生成的部分'}]);
    return {isError:true,stopReason:'cancelled',turnId:'s/r'};
  };
  d.run('readChatReply=play');
  d.app.querySelector('#chat-input').value = '请继续';
  await d.app.querySelector('#chat-form').onsubmit({preventDefault(){}});
  const html = d.app.querySelector('#chat-log').innerHTML;
  assert.match(html,/已停止/);
  assert.match(html,/已生成的部分/);
  assert.doesNotMatch(html,/执行失败/);
});

test('reasoning effort picker tracks model capabilities and resets when switching models', async () => {
  const requests = [];
  const d = dashboard((path, options) => {
    if (path === '/api/models') {
      return {
        active: 'openai/main',
        models: [
          {name:'openai/main', model:'gpt-5', reasoning_effort:'medium', reasoning_efforts:['low','medium','high']},
          {name:'openai/fast', model:'gpt-4o-mini'},
        ],
      };
    }
    const body = JSON.parse(options.body);
    requests.push([path, options.method, body]);
    if (body.model !== undefined) return {modelPreference: body.model, reasoningEffortPreference: ''};
    return {modelPreference: d.run('state.detail.modelPreference || ""'), reasoningEffortPreference: body.reasoningEffort};
  });
  d.app.innerHTML = ['chat-model','model-current','model-default','model-status','chat-effort-field','chat-effort','effort-current','effort-default','effort-status','chat-send']
    .map(id => '<span id="'+id+'"></span>').join('');
  const panel = d.app;
  const field = panel.querySelector('#chat-effort-field');
  const effort = panel.querySelector('#chat-effort');
  const model = panel.querySelector('#chat-model');
  model.parentElement = {};
  effort.parentElement = {};
  panel.querySelector('#model-status').classList = {toggle(){}};
  d.context.panel = panel;
  d.run('state.detail={chatId:"one",card:{id:"task",key:"one",source:"dashboard"},chatEnabled:true,modelSelectionEnabled:true,turnsList:[]}; chatThreads.set("task/one",{}); paintDetail=()=>updateModelPicker(panel,state.detail); mountModelPicker(panel,state.detail)');
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(field.hidden, false);
  assert.equal(panel.querySelector('#effort-current').textContent, '中');
  assert.equal(panel.querySelector('#effort-default').hidden, false);
  assert.match(effort.innerHTML, /value="auto"/);
  assert.match(effort.innerHTML, /value="high"/);
  effort.value = 'high';
  await effort.onchange();
  assert.equal(panel.querySelector('#effort-current').textContent, '高');
  assert.equal(panel.querySelector('#effort-default').hidden, true);
  model.value = 'openai/fast';
  await model.onchange();
  assert.equal(field.hidden, true);
  assert.equal(d.run('state.detail.reasoningEffortPreference'), '');
  assert.deepEqual(requests, [
    ['/api/sessions/one/model', 'PUT', {cardId:'task', reasoningEffort:'high'}],
    ['/api/sessions/one/model', 'PUT', {cardId:'task', model:'openai/fast'}],
  ]);
  // Explicit "auto" as model default must not render a duplicate auto option, and a live role-pinned model wins over catalog.active.
  panel.catalog = {
    active: 'openai/fast',
    models: [
      {name:'openai/fast', model:'gpt-4o-mini'},
      {name:'openai/auto', model:'gpt-5', reasoning_effort:'auto', reasoning_efforts:['low','high']},
    ],
  };
  d.run('state.detail.modelPreference=""; updateModelPicker(panel, state.detail, {model:"gpt-5"})');
  assert.equal(field.hidden, false);
  assert.equal(panel.querySelector('#effort-current').textContent, '自动');
  assert.doesNotMatch(effort.innerHTML, /value="auto"/);
});
