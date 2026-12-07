'use strict';

const resultSources = {a2a:'A2A',trial:uiText("定时试跑"),handoff:uiText("角色交接"), manual:uiText("手动运行模板"), schedule:uiText("定时计划"), webhook:'Webhook', external:uiText("外部工单")};
const resultStates = {canceled:uiText("已撤销"),skipped:uiText("已跳过"),queued:uiText("已受理"), running:uiText("执行中"), completed:uiText("已完成"), failed:uiText("执行失败"), interrupted:uiText("中断待核实")};
const deliveryStates = {waiting:uiText("等待投递"), pending:uiText("待投递"), sending:uiText("投递中"), delivered:uiText("已送达"), failed:uiText("投递失败")};

function resultStatus(e) {
  const status = e.status === 'interrupted' && e.reviewed_at ? uiText("中断已核实") : resultStates[e.status] || e.status;
  const delivery=e.destination?({waiting:uiText("等待生成"),pending:uiText("等待发送到企微"),sending:uiText("企微发送中"),delivered:uiText("企微已接收"),failed:uiText("请核对企微投递")}[e.delivery]):deliveryStates[e.delivery];
  return [status,delivery].filter(Boolean).join(' · ');
}

function pendingExecution(e) {
  return e.delivery === 'failed' || (e.status === 'interrupted' && !e.reviewed_at);
}

function resultTrigger(e) {
  const kind = resultSources[e.source] || '';
  const name = e.source === 'manual' ? e.definition : e.trigger;
  return [kind, name, e.event_type].filter(Boolean).join(' · ') || e.event_id;
}

function historyLink(chat, filter = 'all', before = '') {
  return '#/executions/' + encodeURIComponent(chat) + '/' + (filter === 'pending' ? 'pending' : 'all') + (before ? '/' + encodeURIComponent(before) : '');
}

function resultLink(chat, e, filter, before) {
  return '#/execution/' + encodeURIComponent(chat) + '/' + encodeURIComponent(e.id) +
    (filter ? '/' + filter + (before ? '/' + encodeURIComponent(before) : '') : '');
}

function resultRow(chat, e, filter, before) {
  const summary = e.result && e.status !== 'interrupted' ? e.result : '';
  return `<a class="result-row" href="${resultLink(chat,e,filter,before)}">
    <span class="result-main"><strong>${esc(resultTrigger(e))}</strong>${summary ? `<span class="result-preview">${esc(summary)}</span>` : ''}</span>
    <span class="result-meta"><span class="${pendingExecution(e) || e.status==='failed' ? 'result-attention' : ''}">${esc(resultStatus(e))}</span>
    ${e.at ? `<time datetime="${new Date(e.at*1000).toISOString()}">${dt(e.at*1000)}</time>` : ''}</span></a>`;
}

function executionPanel(detail) {
  const rows = detail.executions;
  if (!rows?.length) return '';
  const chat = detail.chatId || '';
  const latest = rows.reduce((a,b) => b.cursor>a.cursor ? b : a);
  const pending = detail.pendingExecutions ?? rows.filter(pendingExecution).length;
  const actions = [
    pending ? `<a class="result-attention" href="${historyLink(chat,'pending')}">${uiText("待处理")} ${pending}</a>` : '',
    `<a href="${historyLink(chat)}">${uiText("全部执行 →")}</a>`
  ].join('');
  const turn = latest.turn_id ? `<a href="#/turn/${encodeURIComponent(latest.turn_id)}">${uiText("查看轮次")}</a>` : '';
  const retry = latest.delivery === 'failed' && detail.cardManagement && (latest.source==='schedule' || detail.externalEnabled)
    ? `<button type="button" class="card-action" data-redeliver="${esc(latest.id)}">${uiText("补发通知")}</button>` : '';
  return `<section class="panel result-summary"><div class="panel-h"><h3>${uiText("最近执行")}</h3><nav class="result-links">${actions}</nav></div>
    ${resultRow(chat,latest)}${turn || retry ? `<div class="result-links result-shortcuts">${turn}${retry}</div>` : ''}</section>`;
}

function resultsAPI(chat) { return '/api/sessions/' + encodeURIComponent(chat) + '/executions'; }

async function renderExecutionHistory(chat, scope, before) {
  const current = location.hash;
  const filter = scope === 'pending' ? 'pending' : 'all';
  const back = `<a class="backlink" href="#/session/${encodeURIComponent(chat)}">${uiText("← 返回任务")}</a>`;
  const app = $('#app');
  try {
    const q = new URLSearchParams();
    if (before) q.set('before',before);
    if (filter==='pending') q.set('pending','1');
    const data = await api(resultsAPI(chat) + '?' + q);
    if (location.hash !== current) return;
    const tabs = [['all',uiText("全部执行")],['pending',uiText("待处理")]].map(([key,title]) =>
      `<a href="${historyLink(chat,key)}" ${key===filter?'aria-current="page"':''}>${title}</a>`).join('');
    const paging = (before ? `<a href="${historyLink(chat,filter)}">${uiText("回到最新")}</a>` : '') +
      (data.next ? `<a href="${historyLink(chat,filter,data.next)}">${uiText("更早执行 →")}</a>` : '');
    app.innerHTML = pageHeading(data.title || uiText("执行历史"),back) + `<section class="panel result-history"><div class="panel-h"><h3>${uiText("执行历史")}</h3>
      <nav class="result-tabs" aria-label="${uiText("执行筛选")}">${tabs}</nav></div>` +
      (data.executions.map(e=>resultRow(chat,e,filter,before)).join('') || `<p class="empty">${filter==='pending'?uiText("当前没有待处理的执行。"):uiText("暂无执行记录。")}</p>`) +
      (paging ? `<nav class="history-pages result-links">${paging}</nav>` : '') + '</section>';
  } catch (err) { if (location.hash===current) app.innerHTML=pageError(uiText("执行历史"),err,back); }
}

// Historic executions can include a saved copy of the inputs they used.
function materialSummary(set) {
  const rows=(set.items || []).map(item=>{
    const label=esc(item.day)+' · '+esc(item.title)+' · '+esc(new Date(item.at*1000).toLocaleTimeString(uiLocale, {hour:'2-digit',minute:'2-digit'}));
    const link=item.cardKey?'<a class="backlink" target="_blank" rel="noopener" href="'+resultLink(item.cardKey,item)+`">${uiText("查看原执行 ↗")}</a>`:'';
    return '<li><details><summary>'+label+'</summary><pre>'+esc(item.body)+'</pre>'+link+'</details></li>';
  });
  const missing=set.emptyDays?.length?`<p>${uiText("无结果日期 ·")} `+set.emptyDays.map(esc).join('、')+'</p>':'';
  return `<section class="material-summary" aria-label="${uiText("本次输入材料")}"><strong>${uiText("本次输入材料 ·")} `+esc(set.title)+'</strong><p>'+esc(set.from)+` ${uiText("至")} `+esc(set.through)+'</p>'+
    (set.issue?'<p>'+esc(set.issue)+'</p>':'')+(rows.length?'<details><summary>'+rows.length+` ${uiText("份结果")}</summary><ul>`+rows.join('')+'</ul></details>':'')+missing+'</section>';
}

async function renderExecutionResult(chat,id,scope,before) {
  const current=location.hash, app=$('#app');
  const base=resultsAPI(chat)+'/'+encodeURIComponent(id);
  const back=scope ? `<a class="backlink" href="${historyLink(chat,scope,before)}">${uiText("← 执行历史")}</a>` :
    `<a class="backlink" href="#/session/${encodeURIComponent(chat)}">${uiText("← 返回任务")}</a>`;
  try {
    const data=await api(base);
    if (location.hash!==current) return;
    const e=data.execution, files=data.files || [];
    const fileRows=files.map(f=>`<li><span>${esc(f.path)}</span>${f.id ? `<a href="${base}/files/${encodeURIComponent(f.id)}" download>${uiText("下载写入版本")}</a>` : `<small>${uiText("仅有修改记录")}</small>`}</li>`).join('');
    const review=e.reviewed_at ? `<div class="result-note"><strong>${uiText("核实结论")}</strong><p>${esc(e.review)}</p><small>${dt(e.reviewed_at*1000)}</small></div>` :
      e.status==='interrupted' && data.canReview ? `<form id="result-review" class="result-note"><label for="result-note">${uiText("核实结论")}</label><textarea id="result-note" rows="2" required placeholder="${uiText("记录已核对的结果，保存后移出待核实列表")}"></textarea><button class="card-action" type="submit">${uiText("保存核实结论")}</button></form>` : '';
    const retry=e.delivery==='failed' && data.canRedeliver ? `<button id="result-retry" class="card-action">${uiText("补发已保存的结果通知")}</button>` : '';
    const event=['a2a','webhook','external'].includes(e.source) && e.event_id ? `<span>${uiText("事件")} ${esc(e.event_id)}</span>` : '';
    const template=e.definition ? `<span>${uiText("模板")} ${esc(e.definition)} · v${esc(e.version)}</span>` : '';
    const links=data.handoff || {};
    const relatives=(links.parent ? `<a class="backlink" href="${resultLink(chat,{id:links.parent})}">${uiText("← 原执行结果")}</a>` : '') +
      (links.children || []).map(child=>`<a class="backlink" href="${resultLink(chat,child)}">${esc(child.role)} · ${esc(resultStatus(child))} →</a>`).join('');
    const canSend=data.canHandoff && (e.result?.trim() || files.some(f=>f.id));
    const handoffAction=canSend ? `<button type="button" id="result-handoff" class="card-action primary">${uiText("交给其他角色")}</button>` : '';
    const record=links.parent ? `<details class="handoff-material"><summary>${uiText("本次交接内容")}</summary><a class="backlink" href="${resultLink(chat,{id:links.parent})}">${uiText("查看原执行材料")}</a>
      ${(links.files || []).map(f=>`<p>${esc(f.path)}</p>`).join('')}${links.note ? `<p>${uiText("补充要求 ·")} ${esc(links.note)}</p>` : ''}</details>` : '';
    const empty={queued:uiText("正在排队。"),running:uiText("执行中，结果将在完成后显示。")};
    app.innerHTML=pageHeading(data.title || uiText("执行结果"),back) + `<section class="panel result-detail"><div class="panel-h"><h3>${uiText("执行结果")}</h3><div class="result-links"><span>${esc(resultStatus(e))}</span>${handoffAction}</div></div>
      <div class="result-content"><h2>${esc(resultTrigger(e))}</h2><div class="result-facts">${e.at ? `<time>${dt(e.at*1000)}</time>` : ''}${event}${template}${e.simulatedAt?`<span>${uiText("模拟触发 ·")} `+esc(new Date(e.simulatedAt*1000).toLocaleString(uiLocale))+` ${uiText("· 仅后台")}</span>`:''}${e.destination?`<span>${uiText("发送目标 ·")} `+esc(e.destination.bot)+' / '+esc(e.destination.user)+'</span>':''}
      ${links.parent && e.conversationKey ? `<a href="#/session/${encodeURIComponent(e.conversationKey)}">${uiText("打开交接对话 →")}</a>` : ''}${e.turn_id ? `<a href="#/turn/${encodeURIComponent(e.turn_id)}">${uiText("查看轮次 →")}</a>` : ''}</div>
      ${data.materials ? materialSummary(data.materials) : ''}
      ${relatives ? `<nav class="handoff-links result-links" aria-label="${uiText("关联执行")}">${relatives}</nav>` : ''}${record}
      <div class="result-body md">${e.result ? renderMarkdown(e.result) : esc(empty[e.status] || uiText("本次执行没有保存结果正文。"))}</div>
      ${fileRows ? `<section class="result-files"><h3>${uiText("本轮写入的文件")}</h3><ul>${fileRows}</ul></section>` : e.turn_id && !data.recorded ? `<p class="faint">${uiText("轮次录制不可用，无法列出写入文件。")}</p>` : ''}
      ${e.delivery_error ? `<p class="result-attention">${uiText("投递反馈 ·")} ${esc(e.delivery_error)}</p>` : ''}${retry}${review}
      <p id="result-feedback" class="action-error" role="alert"></p></div></section>`;
    const handoffButton=$('#result-handoff',app);
    if (handoffButton) handoffButton.onclick=()=>openHandoff(handoffButton,chat,data);
    const mutate=async (button,action,extra={})=>{
      button.disabled=true;
      try {
        await mutateCard(base+'/'+action,'POST',{cardId:data.cardId,...extra});
        if (location.hash===current) await renderExecutionResult(chat,id,scope,before);
      } catch(err) { if (location.hash===current) $('#result-feedback',app).textContent=err.message; }
      finally { button.disabled=false; }
    };
    const form=$('#result-review',app);
    if (form) form.onsubmit=ev=>{
      ev.preventDefault();
      const note=$('#result-note',form).value.trim();
      if (!note || [...note].length>500) { $('#result-feedback',app).textContent=uiText("请填写 1 至 500 字的核实结论。");return; }
      mutate($('button',form),'review',{note});
    };
    const retryButton=$('#result-retry',app);
    if (retryButton) retryButton.onclick=()=>mutate(retryButton,'redeliver');
    const feedback=$('#result-feedback',app);
    if (!form && (['queued','running'].includes(e.status) || ['pending','sending'].includes(e.delivery))) {
      window.setTimeout(()=>{if (location.hash===current && $('#result-feedback',app)===feedback) renderExecutionResult(chat,id,scope,before);},3000);
    }
  } catch(err) { if (location.hash===current) app.innerHTML=pageError(uiText("执行结果"),err,back); }
}

async function openHandoff(trigger,chat,data) {
  const origin=location.hash;
  trigger.disabled=true;
  let roles, notice;
  try {
    ({roles,notice}=await taskRoleChoices({task:chat}));
  } catch(err) {
    if (location.hash===origin) $('#result-feedback').textContent=err.message;
    trigger.disabled=false;
    return;
  }
  if (location.hash!==origin) {trigger.disabled=false;return;}
  const e=data.execution, files=(data.files || []).filter(f=>f.id);
  const dialog=document.createElement('dialog');
  dialog.className='card-dialog handoff-dialog';
  dialog.setAttribute('aria-labelledby','handoff-title');
  dialog.innerHTML=`<form><h2 id="handoff-title">${uiText("交给其他角色")}</h2>
    <p class="faint">${uiText("在「")}${esc(data.title || uiText("当前任务"))}${uiText("」中新开对话。")}</p>
    <label for="handoff-role">${uiText("接手角色")}</label>
    <select id="handoff-role" required></select>
    <small id="handoff-role-info"></small>${notice?'<small role="status">'+esc(notice)+'</small>':''}
    <fieldset><legend>${uiText("交接材料")}</legend>
      ${e.result?.trim() ? `<details class="handoff-material"><summary>${uiText("执行结果正文 · 已包含")}</summary><pre>${esc(e.result)}</pre></details>` : ''}
      ${files.map(f=>`<label class="handoff-file"><input type="checkbox" name="file" value="${esc(f.id)}"><span>${esc(f.path)}</span><small>${Math.ceil(f.size/1024)} KB</small></label>`).join('')}
    </fieldset>
    <label for="handoff-note">${uiText("补充要求")} <small>${uiText("选填")}</small></label>
    <textarea id="handoff-note" rows="2" placeholder="${uiText("例如，核对周报数字，并标出缺少依据的结论")}"></textarea>
    <p class="action-error" role="alert"></p>
    <div class="dialog-actions"><button type="button" class="card-action">${uiText("取消")}</button><button type="submit" class="card-action primary" disabled>${uiText("确认交接")}</button></div></form>`;
  const form=$('form',dialog),select=$('select',form),note=$('textarea',form);
  fillRoleOptions(select,roles,'default');
  select.prepend(new Option(uiText("选择角色"),'',true,true));
  const cancel=$('button[type="button"]',form),save=$('button[type="submit"]',form);
  const error=$('.action-error',form);
  let busy=false, requestId='',previousInput='';
  function validate() {
    const selected=Array.from(form.querySelectorAll('input:checked'),input=>input.value);
    const chosen=roles.find(role=>role.id===select.value);
    $('#handoff-role-info',form).textContent=chosen?.instruction || '';
    const bytes=new Blob([e.result || '',note.value]).size +
      files.reduce((sum,f)=>sum+(selected.includes(f.id)?f.size:0),0);
    error.textContent=bytes>1024*1024 ? uiText("交接材料合计最多 1 MiB，请减少选中的文件。") : [...note.value.trim()].length>4000 ? uiText("补充要求最多 4000 字。") : '';
    save.disabled=busy || !select.value || (!e.result?.trim() && !selected.length) || !!error.textContent;
    return selected;
  }
  form.oninput=validate;
  form.onchange=validate;
  cancel.onclick=()=>dialog.close();
  dialog.oncancel=ev=>{if(busy)ev.preventDefault();};
  const leave=()=>dialog.close();
  window.addEventListener('hashchange',leave,{once:true});
  dialog.onclose=()=>{window.removeEventListener('hashchange',leave);dialog.remove();trigger.disabled=false;if(trigger.isConnected)trigger.focus();};
  form.onsubmit=async ev=>{
    ev.preventDefault();
    const fileIds=validate();
    if (save.disabled) return;
    const input={cardId:data.cardId,roleId:select.value,note:note.value.trim(),fileIds};
    const signature=JSON.stringify(input);
    if (previousInput!==signature) {previousInput=signature;requestId=newRunRequestId();}
    busy=true;
    for (const control of form.elements) control.disabled=true;
    save.textContent=uiText("交接中…");
    try {
      const receipt=await mutateCard(resultsAPI(chat)+'/'+encodeURIComponent(e.id)+'/handoffs','POST',{...input,requestId});
      if (dialog.open && location.hash===origin) {dialog.close();location.hash=resultLink(chat,{id:receipt.executionId});}
    } catch(err) {error.textContent=err.message;}
    finally {
      busy=false;
      for (const control of form.elements) control.disabled=false;
      save.textContent=uiText("确认交接");
    }
  };
  document.body.append(dialog);dialog.showModal();select.focus();
}
