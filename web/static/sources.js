const sourceTypes={a2a:'A2A',wecom:uiText("企业微信"),webhook:'Webhook',external:uiText("外部工单"),schedule:uiText("定时计划")};
const sourceStates={connected:uiText("已连接"),connecting:uiText("连接中"),disconnected:uiText("连接异常"),disabled:uiText("已停用"),available:uiText("可接收事件"),scheduled:uiText("等待触发"),triggered:uiText("已触发"),expired:uiText("已过期")};
const executionStates={canceled:uiText("已撤销"),skipped:uiText("已跳过"),queued:uiText("等待执行"),running:uiText("执行中"),completed:uiText("已完成"),failed:uiText("执行失败"),interrupted:uiText("执行中断"),deleted:uiText("任务已删除")};
let sourceRequest=0;
const pendingSourceSwitches=new Set();
const scheduleRunRequests=new Map();
function onSourcesPage(){return ['#/sources','#/sources/connections'].includes(location.hash);}

function sourceChoices(title,trigger,choices) {
  const dialog=document.createElement('dialog');
  dialog.className='card-dialog source-picker';dialog.setAttribute('aria-label',title);
  dialog.innerHTML='<header><h2>'+esc(title)+`</h2><button class="card-action" data-close>${uiText("取消")}</button></header>`+
    choices.map(([label,note],i)=>'<button type="button" class="source-choice" data-choice="'+i+'"><span><strong>'+esc(label)+'</strong><small>'+esc(note)+'</small></span></button>').join('');
  let chosen;
  const close=()=>dialog.close();
  $('[data-close]',dialog).onclick=close;
  for(const b of dialog.querySelectorAll('[data-choice]'))b.onclick=()=>{chosen=choices[Number(b.dataset.choice)][2];close();};
  dialog.onclose=()=>{
    dialog.remove();window.removeEventListener('hashchange',close);
    if(!onSourcesPage())return;
    if(chosen)chosen();else trigger?.focus();
  };
  window.addEventListener('hashchange',close,{once:true});document.body.append(dialog);dialog.showModal();
  $('[data-choice]',dialog)?.focus();
}

function selectTriggerConnection(kind,trigger,items,defs) {
  const choices=items.filter(s=>s.type===kind).map(s=>[s.title,
    kind==='wecom'?(s.connection.messageScope==='none'?uiText("添加消息规则"):`${uiText("编辑已有规则 ·")} `+scopeNames[s.connection.messageScope || 'both']):`${uiText("已配置")} `+hookRules(s.connection).length+` ${uiText("条事件规则")}`,
    ()=>editTrigger(s.connection,trigger,defs)]);
  function create(){
    editConnection(null,trigger,kind,async ({id})=>{
      const data=await api('/api/sources').catch(()=>null);
      if(!onSourcesPage())return;
      const saved=data?.sources.find(s=>s.type===kind && s.id===id);
      if(saved){await renderSources();if(onSourcesPage())editTrigger(saved.connection,$('#add-source') || trigger,defs);}
      else{await renderSources();const e=document.querySelector('.source-error');if(e)e.textContent=uiText("连接已保存，请重新打开规则配置。");}
    });
  }
  if(!choices.length){create();return;}
  choices.push([uiText("＋ 新建连接"),uiText("保存连接后继续配置这条规则"),create]);
  sourceChoices(uiText("选择{type}连接",{type:sourceTypes[kind]}),trigger,choices);
}

function sourceRows(items,connections,defs) {
  const rows=[];
  const templateName=(id,fallback)=>id?(defs.find(d=>d.id===id)?.title || uiText("模板不可用")):fallback;
  for(const item of items){
    const c=item.connection,p=item.schedule;
    if(connections){
      if(!c)continue;
      const summaries={
        wecom:['Bot ID '+item.id,c.groupNameIssue].filter(Boolean).join(' · '),
        a2a:c.publicUrl,
        webhook:'POST /api/hooks/'+item.id,
        external:'POST /api/external/'+item.id+'/executions'
      };
      rows.push({item,title:item.title,kind:sourceTypes[item.type],summary:summaries[item.type]});
    }else if(p){
      const freq=({60:uiText("每小时"),1440:uiText("每 24 小时"),10080:uiText("每 7 天")})[p.intervalMinutes] || (p.intervalMinutes?uiText("每 {n} 分钟",{n:p.intervalMinutes}):uiText("仅一次"));
      rows.push({item,title:p.title,kind:uiText("定时计划"),summary:[uiError(p.workspaceIssue),freq,!p.workspaceIssue && p.enabled && `${uiText("下次")} `+dt(p.nextAt*1000),p.intervalMinutes && (p.skipIfBusy?uiText("忙时跳过"):uiText("忙时排队")),templateName(p.definitionId,''),executionStates[p.lastStatus],
        p.destination?`${uiText("发送至")} `+p.destination.bot+' / '+p.destination.user:uiText("仅后台")].filter(Boolean).join(' · ')});
    }else if(item.type==='wecom' && c.messageScope!=='none'){
      rows.push({item,title:scopeNames[c.messageScope || 'both'],kind:uiText("企微消息"),summary:[item.title,templateName(c.definitionId,uiText("直接处理聊天消息"))].join(' · ')});
    }else if(item.type==='a2a'){
      rows.push({item,title:item.title,kind:uiText("A2A 文本任务"),summary:templateName(c.definitionId,uiText("直接处理入站消息"))});
    }else if(item.type==='webhook'){
      hookRules(c).forEach((rule,index)=>rows.push({item,index,title:rule.event_type,kind:uiText("Webhook 事件"),summary:[item.title,
        templateName(rule.definition_id,uiText("自定义指令")),rule.conversation==='new'?uiText("新开对话"):uiText("继续初始对话")].join(' · ')}));
    }
  }
  return rows;
}

async function renderSources(){
  const hash=location.hash,connections=hash==='#/sources/connections',request=++sourceRequest;
  const current=()=>request===sourceRequest && location.hash===hash && onSourcesPage();
  let data,catalog;
  try{[data,catalog]=await Promise.all([api('/api/sources'),api('/api/definitions')]);}
  catch(err){if(current())$('#app').innerHTML=pageError(uiText("触发与连接"),err);return;}
  if(!current())return;
  const app=$('#app'), defs=catalog.definitions, items=data.sources;
  const bots=items.filter(s=>s.type==='wecom').map(s=>s.connection);
  const rules=sourceRows(items,false,defs), conns=sourceRows(items,true,defs),rows=connections?conns:rules;
  const title=connections?uiText("新建连接"):uiText("新建规则");
  const writable=connections?data.manageConnections:data.manageConnections || data.manageSchedules;
  const create=writable?'<button id="add-source" class="card-action primary catalog-create">＋ '+title+'</button>':'';
  const header=pageHeading(uiText("触发与连接"),create)+
    `<nav class="catalog-tabs" aria-label="${uiText("触发与连接")}"><a href="#/sources" `+(!connections?'aria-current="page"':'')+`>${uiText("触发规则")} <span>`+rules.length+'</span></a><a href="#/sources/connections" '+(connections?'aria-current="page"':'')+`>${uiText("连接管理")} <span>`+conns.length+'</span></a></nav><p class="source-error action-error" role="alert"></p>';
  const html=rows.map(({item,title,kind,summary},i)=>{
    const p=item.schedule,ended=['triggered','expired'].includes(item.status);
    const button=(action,label)=>'<button class="card-action" data-action="'+action+'" data-row="'+i+'">'+label+'</button>';
    let controls='';
    if(!p?.workspaceIssue && p?.enabled && p.intervalMinutes>0 && data.manageSchedules)controls+=button('run',uiText("立即执行"));
    if(p && !p.workspaceIssue && data.manageSchedules)controls+=button('trial',uiText("试跑"));
    if(p?.latestTrial && p.cardKey)controls+='<a class="backlink" href="'+resultLink(p.cardKey,{id:p.latestTrial})+`">${uiText("最近试跑")}</a>`;
    if(p?.cardKey)controls+='<a class="backlink" href="#/session/'+encodeURIComponent(p.cardKey)+`">${uiText("查看任务")}</a>`;
    if(item.type==='webhook')controls+=button('test',uiText("测试与记录"));
    if(connections && data.manageConnections && ['wecom','webhook'].includes(item.type))controls+=button('connection',uiText("配置连接"));
    if(!connections && !p && item.type!=='a2a' && data.manageConnections)controls+=button('edit',uiText("编辑规则"))+button('remove',uiText("移除规则"));
    if(p && data.manageSchedules){
      if(!ended){
        controls+=button('destination',uiText("发送目标"));
        if(defs.length)controls+=button('bind',p.definitionId?uiText("更换模板"):uiText("绑定模板"));
      }
      controls+=button('remove',uiText("删除计划"));
    }
    if((connections && data.manageConnections || p && data.manageSchedules) && !ended && !p?.workspaceIssue){
      const enabled=p?p.enabled:item.connection.enabled;
      controls+='<button type="button" role="switch" aria-label="'+esc(title+' · '+(p?uiText("启用计划"):uiText("启用连接")))+'" aria-checked="'+enabled+'" class="source-switch" data-action="switch" data-row="'+i+`"><span></span>${uiText("启用")}</button>`;
    }
    const status=p?.workspaceIssue?uiText("工作区不可用"):!connections && !p?(item.connection.enabled?uiText("已配置"):uiText("连接已停用")):sourceStates[item.status];
    return '<li class="channel-row schedule-row source-entry"><div class="channel-identity"><small>'+esc(kind)+'</small><strong>'+esc(title)+'</strong><small>'+esc(summary)+'</small></div><span class="channel-status" data-status="'+esc(item.status)+'">'+esc(status)+'</span><div class="source-actions">'+controls+'</div></li>';
  }).join('');
  if(!$('#source-view',app))app.innerHTML='<section id="source-view"></section>';
  paintHTML($('#source-view',app),header+(html?'<ul class="panel channel-list">'+html+'</ul>':catalogEmpty(connections?uiText("暂无连接"):uiText("暂无触发规则"),connections?uiText("添加企微或 Webhook 连接，供规则使用。"):uiText("新建规则，选择任务的触发条件。"))));
  const trigger=$('#add-source',app);
  if(trigger)trigger.onclick=()=>{
    const choices=[];
    if(!connections && data.manageSchedules)choices.push([uiText("定时计划"),uiText("按指定时间或间隔执行任务"),()=>newSchedule(trigger,defs,bots,data.manageConnections)]);
    if(data.manageConnections)for(const [k,name,note] of [['wecom',uiText("企微消息"),uiText("收到群内 @ 或私聊消息时执行")],['webhook',uiText("Webhook 事件"),uiText("收到匹配的业务事件时执行")]]){
      choices.push(connections?[sourceTypes[k],k==='wecom'?uiText("配置机器人身份和凭证"):uiText("配置业务系统的入站凭证"),()=>editConnection(null,trigger,k)]:
        [name,note,()=>selectTriggerConnection(k,trigger,items,defs)]);
    }
    sourceChoices(title,trigger,choices);
  };
  for(const b of app.querySelectorAll('[data-action]')) b.onclick=async ()=>{
    const {item,index,title}=rows[Number(b.dataset.row)],c=item.connection,p=item.schedule;
    switch(b.dataset.action){
      case 'connection':return editConnection(c,b,item.type);
      case 'edit':return editTrigger(c,b,defs,index);
      case 'run':{
        const request=scheduleRunRequests.get(p.id) || {id:newRunRequestId(),busy:false};
        if(request.busy)return;
        scheduleRunRequests.set(p.id,request);
        request.busy=b.disabled=true;
        try {
          const run=await mutateCard('/api/sources/schedules/'+encodeURIComponent(p.id)+'/runs','POST',{requestId:request.id});
          scheduleRunRequests.delete(p.id);
          if(location.hash===hash)location.hash=resultLink(run.cardKey,run);
        } catch(err) {
          if(location.hash===hash)$('.source-error',app).textContent=err.message;
        } finally { request.busy=b.disabled=false; }
        return;
      }
      case 'trial':return openScheduleTrial(b,p);
      case 'bind':return bindPlanDialog(b,item,defs);
      case 'destination':return editPlanDestination(b,p,bots,data.manageConnections);
      case 'test':return openHookDiagnostics(item.id,hookRules(c)[index ?? 0]?.event_type,b);
      case 'remove':{
        const remove=async()=>{
          if(p)return mutateCard('/api/sources/schedules/'+encodeURIComponent(item.id),'DELETE');
          const rules=hookRules(c);
          const change=item.type==='wecom'?{messageScope:'none'}:{ruleVersion:c.ruleVersion,rules:rules.filter((_,i)=>i!==index)};
          await mutateCard('/api/sources/connections/'+item.type+'/'+encodeURIComponent(item.id),'PUT',{section:'rules',type:item.type,id:item.id,...change});
        };
        return showCardDialog({title:p?uiText("删除定时计划"):uiText("移除触发规则"),description:uiText("停止「")+title+uiText("」后续触发，已创建的任务仍可查看。"),confirm:p?uiText("删除计划"):uiText("移除规则"),pending:uiText("处理中…"),submit:remove},b);
      }
      case 'switch':{
        const key=item.type+'/'+item.id;
        if(pendingSourceSwitches.has(key))return;
        pendingSourceSwitches.add(key);b.setAttribute('aria-busy','true');
        try{await mutateCard('/api/sources/state/'+item.type+'/'+encodeURIComponent(item.id),'PUT',{enabled:b.getAttribute('aria-checked')!=='true'});}
        catch(err){if(location.hash===hash)$('.source-error',app).textContent=err.message;return;}
        finally{pendingSourceSwitches.delete(key);b.removeAttribute('aria-busy');}
        if(location.hash===hash){await renderSources();app.querySelector('[data-action="switch"][data-row="'+b.dataset.row+'"]')?.focus();}
      }
    }
  };
}
