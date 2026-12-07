// The editor saves only the section displayed. Credentials and trigger rules have separate lifetimes.
function sourceDialog(title, trigger, fields, save, afterSave, confirm=uiText("保存"),canTest=false) {
  const dialog=document.createElement('dialog');
  dialog.className='card-dialog channel-dialog schedule-dialog';
  dialog.setAttribute('aria-label',title);
  dialog.innerHTML='<form><h2>'+esc(title)+'</h2>'+fields+`<p class="action-error" role="alert"></p><div class="dialog-actions"><button type="button" class="card-action" data-cancel>${uiText("取消")}</button><button type="submit" class="card-action primary">`+esc(confirm)+'</button>'+(canTest?`<button type="submit" class="card-action" value="test">${uiText("保存并测试")}</button>`:'')+'</div></form>';
  const close=()=>dialog.close(), submit=$('[type=submit]',dialog);
  let busy=false, saved=false, value, test=false;
  $('[data-cancel]',dialog).onclick=close;
  dialog.oncancel=e=>{if(busy)e.preventDefault();};
  dialog.onclose=()=>{
    window.removeEventListener('hashchange',close);dialog.remove();
    if(!onSourcesPage())return;
    if(trigger?.isConnected)trigger.focus();
    if(saved)afterSave?.(value,test);
  };
  $('form',dialog).onsubmit=async e=>{
    e.preventDefault();if(busy)return;
    test=e.submitter?.value==='test';busy=true;submit.disabled=true;$('[data-cancel]',dialog).disabled=true;
    const error=$('.action-error',dialog);error.textContent='';
    try{value=await save(dialog);saved=true;if(dialog.open)close();}
    catch(err){error.textContent=err.message;}
    finally{busy=false;submit.disabled=false;$('[data-cancel]',dialog).disabled=false;}
  };
  window.addEventListener('hashchange',close,{once:true});document.body.append(dialog);dialog.showModal();
  return dialog;
}

function hookRules(channel) {
  return channel.rules || (channel.eventType ? [{event_type:channel.eventType,instruction:channel.instruction,definition_id:channel.definitionId}] : []);
}
const scopeNames={both:uiText("群内 @ 或私聊消息"),group:uiText("仅群内 @"),single:uiText("仅私聊消息"),none:uiText("未配置消息规则")};

function editConnection(channel,trigger,kind,afterSave=renderSources) {
  const hook=kind==='webhook';
  const dialog=sourceDialog((channel?uiText("配置"):uiText("新建"))+(hook?` ${uiText("Webhook 连接")}`:uiText("企微连接")),trigger,
    '<label for="conn-id">'+(hook?uiText("来源 ID"):'Bot ID')+'</label><input id="conn-id" required autocomplete="off" '+(channel?'readonly':'')+'>'+
    '<label for="conn-secret">'+(hook?uiText("入站令牌"):'Secret')+'</label><input id="conn-secret" type="password" autocomplete="new-password" '+(channel?`placeholder="${uiText("留空沿用已保存的凭证")}"`:'required')+'>'+
    (hook?'':`<label for="conn-names">${uiText("机器人名称及别名")}</label><input id="conn-names" placeholder="${uiText("多个名称用逗号分隔")}">`)+
    `<label class="channel-enabled"><input id="conn-enabled" type="checkbox">${uiText("启用连接")}</label>`,async d=>{
      const id=$('#conn-id',d).value.trim(), names=($('#conn-names',d)?.value || '').split(/[,，]/).map(s=>s.trim()).filter(Boolean);
      await mutateCard('/api/sources/connections'+(channel?'/'+kind+'/'+encodeURIComponent(id):''),channel?'PUT':'POST',{
        section:'connection',type:kind,id,secret:$('#conn-secret',d).value,names,enabled:$('#conn-enabled',d).checked});
      return {id,names,enabled:$('#conn-enabled',d).checked};
    },afterSave);
  $('#conn-id',dialog).value=channel?.id || '';
  $('#conn-enabled',dialog).checked=channel?.enabled ?? true;
  if(!hook)$('#conn-names',dialog).value=(channel?.names || []).join('，');
  $(channel?'#conn-secret':'#conn-id',dialog).focus();
}

function editTrigger(channel,trigger,definitions,ruleIndex=-1) {
  const kind=channel.type,hook=kind==='webhook',rules=hookRules(channel),rule=rules[ruleIndex] || {};
  const title=hook?(ruleIndex<0?uiText("新建 Webhook 事件规则"):uiText("编辑 Webhook 事件规则")):uiText("配置企微消息规则");
  let getWorkspace, choice;
  const dialog=sourceDialog(title,trigger,`<p class="page-note">${uiText("连接 ·")} `+esc(channel.names?.[0] || channel.id)+'</p>'+
    (hook?`<label for="hook-event">${uiText("事件类型")}</label><input id="hook-event" required maxlength="160" placeholder="${uiText("例如 release.published")}">`+
      definitionChoice(definitions,rule.definition_id)+
      `<label for="hook-instruction">${uiText("任务指令")}</label><textarea id="hook-instruction" rows="3" required maxlength="16000"></textarea>`+
      `<label for="hook-mode">${uiText("同一任务再次触发时")}</label><select id="hook-mode"><option value="continue">${uiText("继续初始对话")}</option><option value="new">${uiText("新开对话")}</option></select>`:
      `<label for="message-scope">${uiText("接收哪些消息")}</label><select id="message-scope">`+Object.entries(scopeNames).filter(([k])=>k!=='none').map(([k,v])=>'<option value="'+k+'">'+v+'</option>').join('')+'</select>'+
      `<label for="chat-template">${uiText("任务模板")}</label><select id="chat-template"><option value="">${uiText("直接处理聊天消息")}</option>`+definitions.map(d=>'<option value="'+esc(d.id)+'">'+esc(d.title)+'</option>').join('')+'</select>')+
    workspaceField({source:true})+(hook?`<p class="page-note">${uiText("同一连接的规则共用此工作区设置，适用于新任务。")}</p>`:''),
    async d=>{
      const payload={section:'rules',type:kind,id:channel.id};
      if(hook){
        const next={event_type:$('#hook-event',d).value.trim(),definition_id:choice.value,instruction:choice.value?'':$('#hook-instruction',d).value.trim(),conversation:$('#hook-mode',d).value};
        if(rules.some((r,i)=>i!==ruleIndex && r.event_type===next.event_type))throw new Error(uiText("此连接已有同名事件规则。"));
        payload.ruleVersion=channel.ruleVersion;payload.rules=rules.slice();
        payload.rules[ruleIndex<0?rules.length:ruleIndex]=next;
      } else {
        payload.messageScope=$('#message-scope',d).value;payload.setTemplate=true;payload.definitionId=$('#chat-template',d).value;
      }
      payload.workspaceId=await getWorkspace();
      await mutateCard('/api/sources/connections/'+kind+'/'+encodeURIComponent(channel.id),'PUT',payload);
      return hook ? $('#hook-event',d).value.trim() : '';
    },async (event,test)=>{
      await renderSources();
      if(test && onSourcesPage())openHookDiagnostics(channel.id,event,document.querySelector('[data-action="test"]'));
    },uiText("保存"),hook);
  getWorkspace=bindWorkspaceField(dialog,channel.workspaceId);
  if(hook){
    $('#hook-event',dialog).value=rule.event_type || '';$('#hook-instruction',dialog).value=rule.instruction || '';
    $('#hook-mode',dialog).value=rule.conversation || 'continue';
    choice=bindDefinitionChoice(dialog,'#hook-instruction');$('#hook-event',dialog).focus();
  } else {
    $('#message-scope',dialog).value=channel.messageScope==='none'?'both':channel.messageScope || 'both';
    $('#chat-template',dialog).value=channel.definitionId || '';$('#message-scope',dialog).focus();
  }
}
