'use strict';

const hookOutcomes = {
  accepted:uiText("已受理"), duplicate:uiText("重复投递"), unmatched:uiText("类型未匹配"), disabled:uiText("来源已停用"),
  id_conflict:uiText("事件 ID 冲突"), deleted:uiText("原任务已删除"), deleting:uiText("任务正在删除"),
  workspace_changed:uiText("工作区配置冲突"), workspace_missing:uiText("工作区不可用"), workspace_unavailable:uiText("触发源不能绑定其他任务的默认工作区"), template_missing:uiText("任务模板不可用"),
  invalid:uiText("请求格式无效"), credential_changed:uiText("凭证已变更"), error:uiText("接收失败")
};

function hookExecutionLink(row) {
  return row.cardKey && row.executionId
    ? '<a class="backlink" href="'+resultLink(row.cardKey,{id:row.executionId})+`">${uiText("查看执行 →")}</a>` : '';
}

function hookPlanHTML(plan) {
  const hit = plan.outcome === 'accepted';
  const title = hit ? {initial:uiText("新建任务，使用初始对话"),new:uiText("沿用任务，新开对话"),continue:uiText("沿用任务，继续初始对话")}[plan.conversation] :
    hookOutcomes[plan.outcome] || plan.outcome;
  const facts = [];
  if (hit) {
    facts.push([uiText("命中规则"),esc(plan.rule)], [uiText("任务"),plan.cardKey
      ? '<a class="backlink" href="#/session/'+encodeURIComponent(plan.cardKey)+'">'+esc(plan.cardTitle)+'</a>' : esc(plan.cardTitle)],
      [uiText("任务模板"),plan.template ? esc(plan.template)+' · v'+esc(plan.version) : uiText("自定义指令")],
      [uiText("执行角色"),esc(plan.agent || uiText("NekoCode 默认 Agent"))]);
    const path = esc(plan.workspacePath);
    if (plan.workspaceName) facts.push([uiText("工作区"),esc(plan.workspaceName)+'<small>'+path+'</small>']);
    else facts.push([plan.conversation==='initial' ? uiText("任务目录") : uiText("工作目录"),plan.conversation==='initial' ? `${uiText("在此目录下创建任务子目录")}<small>`+path+'</small>' : path]);
  } else if (plan.outcome==='unmatched') {
    facts.push([uiText("收到的类型"),esc(plan.eventType)],[uiText("已配置的类型"),(plan.expected || []).map(esc).join('、') || uiText("尚未配置事件规则")]);
  }
  const notes = {duplicate:uiText("相同事件已受理。再次投递会返回原执行。"), disabled:uiText("启用此来源后可重新测试。"),
    id_conflict:uiText("该 ID 已用于其他内容。新的事件需要使用新 ID。"), deleted:uiText("这个 ID 对应已删除的任务，重投仍会返回已删除。"),
    deleting:uiText("任务删除完成后可用新事件再次触发。"),workspace_changed:uiText("已有任务记录的来源目录与当前配置不同。")};
  return '<strong>'+esc(title)+'</strong>'+
    (notes[plan.outcome] ? '<p>'+notes[plan.outcome]+'</p>' : '')+
    (facts.length ? '<dl>'+facts.map(([name,value])=>'<dt>'+name+'</dt><dd>'+value+'</dd>').join('')+'</dl>' : '')+
    (hit && plan.instruction ? `<details><summary>${uiText("查看任务指令")}</summary><pre>`+esc(plan.instruction)+'</pre></details>' : '')+
    hookExecutionLink(plan);
}

function hookReceiptHTML(row) {
  const time = new Date(row.at);
  const meta = [row.event && 'ID '+row.event,row.subject && `${uiText("对象")} `+row.subject].filter(Boolean);
  return '<li><div class="hook-receipt-head"><strong>'+esc(row.kind || uiText("入站请求"))+'</strong><span>'+esc(hookOutcomes[row.outcome] || row.outcome)+' · HTTP '+esc(row.code)+'</span></div>'+
    (meta.length ? '<p>'+esc(meta.join(' · '))+'</p>' : '')+
    '<div class="hook-receipt-foot"><time datetime="'+time.toISOString()+'">'+esc(time.toLocaleString(uiLocale,{hour12:false}))+'</time>'+hookExecutionLink(row)+'</div></li>';
}

function openHookDiagnostics(id, eventType, trigger) {
  const dialog = document.createElement('dialog');
  dialog.className = 'card-dialog hook-diagnostics';
  dialog.setAttribute('aria-labelledby','hook-title');
  dialog.innerHTML = '<header><h2 id="hook-title">Webhook · '+esc(id)+`</h2><button type="button" class="card-action" data-close>${uiText("关闭")}</button></header>`+
    `<div class="hook-tabs" role="group" aria-label="${uiText("诊断视图")}"><button aria-pressed="true" aria-controls="hook-preview">${uiText("测试规则")}</button><button aria-pressed="false" aria-controls="hook-history">${uiText("最近接收")}</button></div>`+
    `<section id="hook-preview"><form><label for="hook-sample">${uiText("事件样例")}</label><textarea id="hook-sample" rows="7" required spellcheck="false"></textarea>`+
    `<div class="hook-tools"><p>${uiText("按已保存的规则预演。样例仅用于匹配，不会启动任务。")}</p><button class="card-action primary" type="submit">${uiText("运行预演")}</button></div></form>`+
    '<div id="hook-result" aria-live="polite"></div></section>'+
    `<section id="hook-history" hidden><div class="hook-tools"><p>${uiText("此来源最近 500 条已认证投递")}</p><button class="card-action" data-refresh>${uiText("刷新")}</button></div>`+
    `<p role="status" data-history-status></p><ol class="hook-receipts"></ol><button class="card-action" data-more hidden>${uiText("显示更多")}</button></section>`;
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
    status.textContent = receipts.length ? `${uiText("显示")} `+visible+' / '+receipts.length+` ${uiText("条")}` : uiText("暂无接收记录");
  }
  async function readHistory() {
    const request = ++historyRequest;
    status.textContent = uiText("正在读取…");
    try {
      const rows = await api(base+'/receipts');
      if (!dialog.open || request!==historyRequest) return;
      receipts = rows; visible = 0; list.replaceChildren(); showMore();
    } catch (err) {
      if (dialog.open && request===historyRequest) status.textContent = uiText("读取失败，请重试。");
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
    run.disabled = true; result.textContent = uiText("正在预演…");
    try {
      // Preserve the original JSON, including integers beyond JavaScript's safe range.
      const response = await fetch(base+'/preview',{method:'POST',headers:{'Content-Type':'application/json'},body:sample.value});
      if (response.status===401) { location.assign('/login'); return; }
      const plan = await response.json();
      if (!response.ok) throw new Error(uiError(plan.error) || uiText("预演失败"));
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
