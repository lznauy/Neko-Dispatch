'use strict';

const hookOutcomes = {
  accepted:'已受理', duplicate:'重复投递', unmatched:'类型未匹配', disabled:'来源已停用',
  id_conflict:'事件 ID 冲突', deleted:'原任务已删除', deleting:'任务正在删除',
  workspace_changed:'工作区配置冲突', workspace_missing:'工作区不可用', workspace_unavailable:'触发源不能绑定其他任务的默认工作区', template_missing:'任务模板不可用',
  invalid:'请求格式无效', credential_changed:'凭证已变更', error:'接收失败'
};

function hookExecutionLink(row) {
  return row.cardKey && row.executionId
    ? '<a class="backlink" href="'+resultLink(row.cardKey,{id:row.executionId})+'">查看执行 →</a>' : '';
}

function hookPlanHTML(plan) {
  const hit = plan.outcome === 'accepted';
  const title = hit ? {initial:'新建任务，使用初始对话',new:'沿用任务，新开对话',continue:'沿用任务，继续初始对话'}[plan.conversation] :
    hookOutcomes[plan.outcome] || plan.outcome;
  const facts = [];
  if (hit) {
    facts.push(['命中规则',esc(plan.rule)], ['任务',plan.cardKey
      ? '<a class="backlink" href="#/session/'+encodeURIComponent(plan.cardKey)+'">'+esc(plan.cardTitle)+'</a>' : esc(plan.cardTitle)],
      ['任务模板',plan.template ? esc(plan.template)+' · v'+esc(plan.version) : '自定义指令'],
      ['执行角色',esc(plan.agent || 'NekoCode 默认 Agent')]);
    const path = esc(plan.workspacePath);
    if (plan.workspaceName) facts.push(['工作区',esc(plan.workspaceName)+'<small>'+path+'</small>']);
    else facts.push([plan.conversation==='initial' ? '任务目录' : '工作目录',plan.conversation==='initial' ? '在此目录下创建任务子目录<small>'+path+'</small>' : path]);
  } else if (plan.outcome==='unmatched') {
    facts.push(['收到的类型',esc(plan.eventType)],['已配置的类型',(plan.expected || []).map(esc).join('、') || '尚未配置事件规则']);
  }
  const notes = {duplicate:'相同事件已受理。再次投递会返回原执行。', disabled:'启用此来源后可重新测试。',
    id_conflict:'该 ID 已用于其他内容。新的事件需要使用新 ID。', deleted:'这个 ID 对应已删除的任务，重投仍会返回已删除。',
    deleting:'任务删除完成后可用新事件再次触发。',workspace_changed:'已有任务记录的来源目录与当前配置不同。'};
  return '<strong>'+esc(title)+'</strong>'+
    (notes[plan.outcome] ? '<p>'+notes[plan.outcome]+'</p>' : '')+
    (facts.length ? '<dl>'+facts.map(([name,value])=>'<dt>'+name+'</dt><dd>'+value+'</dd>').join('')+'</dl>' : '')+
    (hit && plan.instruction ? '<details><summary>查看任务指令</summary><pre>'+esc(plan.instruction)+'</pre></details>' : '')+
    hookExecutionLink(plan);
}

function hookReceiptHTML(row) {
  const time = new Date(row.at);
  const meta = [row.event && 'ID '+row.event,row.subject && '对象 '+row.subject].filter(Boolean);
  return '<li><div class="hook-receipt-head"><strong>'+esc(row.kind || '入站请求')+'</strong><span>'+esc(hookOutcomes[row.outcome] || row.outcome)+' · HTTP '+esc(row.code)+'</span></div>'+
    (meta.length ? '<p>'+esc(meta.join(' · '))+'</p>' : '')+
    '<div class="hook-receipt-foot"><time datetime="'+time.toISOString()+'">'+esc(time.toLocaleString('zh-CN',{hour12:false}))+'</time>'+hookExecutionLink(row)+'</div></li>';
}

function openHookDiagnostics(id, eventType, trigger) {
  const dialog = document.createElement('dialog');
  dialog.className = 'card-dialog hook-diagnostics';
  dialog.setAttribute('aria-labelledby','hook-title');
  dialog.innerHTML = '<header><h2 id="hook-title">Webhook · '+esc(id)+'</h2><button type="button" class="card-action" data-close>关闭</button></header>'+
    '<div class="hook-tabs" role="group" aria-label="诊断视图"><button aria-pressed="true" aria-controls="hook-preview">测试规则</button><button aria-pressed="false" aria-controls="hook-history">最近接收</button></div>'+
    '<section id="hook-preview"><form><label for="hook-sample">事件样例</label><textarea id="hook-sample" rows="7" required spellcheck="false"></textarea>'+
    '<div class="hook-tools"><p>按已保存的规则预演。样例仅用于匹配，不会启动任务。</p><button class="card-action primary" type="submit">运行预演</button></div></form>'+
    '<div id="hook-result" aria-live="polite"></div></section>'+
    '<section id="hook-history" hidden><div class="hook-tools"><p>此来源最近 500 条已认证投递</p><button class="card-action" data-refresh>刷新</button></div>'+
    '<p role="status" data-history-status></p><ol class="hook-receipts"></ol><button class="card-action" data-more hidden>显示更多</button></section>';
  const base = '/api/sources/webhooks/'+encodeURIComponent(id);
  const preview = $('#hook-preview',dialog), history = $('#hook-history',dialog);
  const sample = $('#hook-sample',dialog), result = $('#hook-result',dialog), run = $('button[type=submit]',preview);
  const status = $('[data-history-status]',history), list = $('ol',history), more = $('[data-more]',history);
  const tabs = [...dialog.querySelectorAll('.hook-tabs button')];
  sample.value = JSON.stringify({event_id:'sample-001',event_type:eventType || 'example.created',subject:'A-123',data:{}},null,2);
  let previewRequest = 0, historyRequest = 0, receipts = [], visible = 0;
  function showMore() {
    const next = receipts.slice(visible,visible+20);
    list.insertAdjacentHTML('beforeend',next.map(hookReceiptHTML).join(''));
    visible += next.length;
    more.hidden = visible >= receipts.length;
    status.textContent = receipts.length ? '显示 '+visible+' / '+receipts.length+' 条' : '暂无接收记录';
  }
  async function readHistory() {
    const request = ++historyRequest;
    status.textContent = '正在读取…';
    try {
      const rows = await api(base+'/receipts');
      if (!dialog.open || request!==historyRequest) return;
      receipts = rows; visible = 0; list.replaceChildren(); showMore();
    } catch (err) {
      if (dialog.open && request===historyRequest) status.textContent = '读取失败，请重试。';
    }
  }
  more.onclick = showMore;
  $('[data-refresh]',history).onclick = readHistory;
  tabs.forEach((tab,index)=>{tab.onclick = () => {
    const recent = index===1;
    if (history.hidden === !recent) return;
    tabs.forEach((t,i)=>t.setAttribute('aria-pressed',String(i===index)));
    preview.hidden = recent; history.hidden = !recent;
    if (recent) readHistory();
  };});
  sample.oninput = () => { previewRequest++; run.disabled = false; result.replaceChildren(); };
  $('form',preview).onsubmit = async ev => {
    ev.preventDefault();
    const request = ++previewRequest;
    run.disabled = true; result.textContent = '正在预演…';
    try {
      // Preserve the original JSON, including integers beyond JavaScript's safe range.
      const response = await fetch(base+'/preview',{method:'POST',headers:{'Content-Type':'application/json'},body:sample.value});
      if (response.status===401) { location.assign('/login'); return; }
      const plan = await response.json();
      if (!response.ok) throw new Error(plan.error || '预演失败');
      if (dialog.open && request===previewRequest) result.innerHTML = hookPlanHTML(plan);
    } catch (err) {
      if (dialog.open && request===previewRequest) result.textContent = err.message;
    } finally { if (request===previewRequest) run.disabled=false; }
  };
  const close = () => dialog.close();
  $('[data-close]',dialog).onclick = close;
  dialog.onclose = () => {
    window.removeEventListener('hashchange',close); dialog.remove();
    if (onSourcesPage()) (trigger?.isConnected ? trigger : document.querySelector('[data-action="test"]'))?.focus();
  };
  window.addEventListener('hashchange',close,{once:true});
  document.body.append(dialog); dialog.showModal(); tabs[0].focus();
}
