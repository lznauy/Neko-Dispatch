const sourceTypes={a2a:'A2A',wecom:'企业微信',webhook:'Webhook',external:'外部工单',schedule:'定时计划'};
const sourceStates={connected:'已连接',connecting:'连接中',disconnected:'连接异常',disabled:'已停用',available:'可接收事件',scheduled:'等待触发',triggered:'已触发',expired:'已过期'};
const executionStates={canceled:'已撤销',skipped:'已跳过',queued:'等待执行',running:'执行中',completed:'已完成',failed:'执行失败',interrupted:'执行中断',deleted:'任务已删除'};
let sourceRequest=0;
const pendingSourceSwitches=new Set();
const scheduleRunRequests=new Map();
function onSourcesPage(){return ['#/sources','#/sources/connections'].includes(location.hash);}

function sourceChoices(title,trigger,choices) {
  const dialog=document.createElement('dialog');
  dialog.className='card-dialog source-picker';dialog.setAttribute('aria-label',title);
  dialog.innerHTML='<header><h2>'+esc(title)+'</h2><button class="card-action" data-close>取消</button></header>'+
    choices.map(([label,note],i)=>'<button type="button" class="source-choice" data-choice="'+i+'"><span><strong>'+esc(label)+'</strong><small>'+esc(note)+'</small></span><span aria-hidden="true">›</span></button>').join('');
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
    kind==='wecom'?(s.connection.messageScope==='none'?'添加消息规则':'编辑已有规则 · '+scopeNames[s.connection.messageScope || 'both']):'已配置 '+hookRules(s.connection).length+' 条事件规则',
    ()=>editTrigger(s.connection,trigger,defs)]);
  function create(){
    editConnection(null,trigger,kind,async ({id})=>{
      const data=await api('/api/sources').catch(()=>null);
      if(!onSourcesPage())return;
      const saved=data?.sources.find(s=>s.type===kind && s.id===id);
      if(saved){await renderSources();if(onSourcesPage())editTrigger(saved.connection,$('#add-source') || trigger,defs);}
      else{await renderSources();const e=document.querySelector('.source-error');if(e)e.textContent='连接已保存，请重新打开规则配置。';}
    });
  }
  if(!choices.length){create();return;}
  choices.push(['＋ 新建连接','保存连接后继续配置这条规则',create]);
  sourceChoices('选择'+sourceTypes[kind]+'连接',trigger,choices);
}

function sourceRows(items,connections,defs) {
  const rows=[];
  const templateName=(id,fallback)=>id?(defs.find(d=>d.id===id)?.title || '模板不可用'):fallback;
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
      const freq=({60:'每小时',1440:'每 24 小时',10080:'每 7 天'})[p.intervalMinutes] || (p.intervalMinutes?'每 '+p.intervalMinutes+' 分钟':'仅一次');
      rows.push({item,title:p.title,kind:'定时计划',summary:[p.workspaceIssue,freq,!p.workspaceIssue && p.enabled && '下次 '+dt(p.nextAt*1000),p.intervalMinutes && (p.skipIfBusy?'忙时跳过':'忙时排队'),templateName(p.definitionId,''),executionStates[p.lastStatus],
        p.destination?'发送至 '+p.destination.bot+' / '+p.destination.user:'仅后台'].filter(Boolean).join(' · ')});
    }else if(item.type==='wecom' && c.messageScope!=='none'){
      rows.push({item,title:scopeNames[c.messageScope || 'both'],kind:'企微消息',summary:[item.title,templateName(c.definitionId,'直接处理聊天消息')].join(' · ')});
    }else if(item.type==='a2a'){
      rows.push({item,title:item.title,kind:'A2A 文本任务',summary:templateName(c.definitionId,'直接处理入站消息')});
    }else if(item.type==='webhook'){
      hookRules(c).forEach((rule,index)=>rows.push({item,index,title:rule.event_type,kind:'Webhook 事件',summary:[item.title,
        templateName(rule.definition_id,'自定义指令'),rule.conversation==='new'?'新开对话':'继续初始对话'].join(' · ')}));
    }
  }
  return rows;
}

async function renderSources(){
  const hash=location.hash,connections=hash==='#/sources/connections',request=++sourceRequest;
  const current=()=>request===sourceRequest && location.hash===hash && onSourcesPage();
  let data,catalog;
  try{[data,catalog]=await Promise.all([api('/api/sources'),api('/api/definitions')]);}
  catch(err){if(current())$('#app').innerHTML=pageError('触发与连接',err);return;}
  if(!current())return;
  const app=$('#app'), defs=catalog.definitions, items=data.sources;
  const bots=items.filter(s=>s.type==='wecom').map(s=>s.connection);
  const rules=sourceRows(items,false,defs), conns=sourceRows(items,true,defs),rows=connections?conns:rules;
  const title=connections?'新建连接':'新建规则';
  const writable=connections?data.manageConnections:data.manageConnections || data.manageSchedules;
  const create=writable?'<button id="add-source" class="card-action primary catalog-create">＋ '+title+'</button>':'';
  const header=pageHeading('触发与连接',create)+
    '<nav class="catalog-tabs" aria-label="触发与连接"><a href="#/sources" '+(!connections?'aria-current="page"':'')+'>触发规则 <span>'+rules.length+'</span></a><a href="#/sources/connections" '+(connections?'aria-current="page"':'')+'>连接管理 <span>'+conns.length+'</span></a></nav><p class="source-error action-error" role="alert"></p>';
  const html=rows.map(({item,title,kind,summary},i)=>{
    const p=item.schedule,ended=['triggered','expired'].includes(item.status);
    const button=(action,label)=>'<button class="card-action" data-action="'+action+'" data-row="'+i+'">'+label+'</button>';
    let controls='';
    if(!p?.workspaceIssue && p?.enabled && p.intervalMinutes>0 && data.manageSchedules)controls+=button('run','立即执行');
    if(p && !p.workspaceIssue && data.manageSchedules)controls+=button('trial','试跑');
    if(p?.latestTrial && p.cardKey)controls+='<a class="backlink" href="'+resultLink(p.cardKey,{id:p.latestTrial})+'">最近试跑</a>';
    if(p?.cardKey)controls+='<a class="backlink" href="#/session/'+encodeURIComponent(p.cardKey)+'">查看任务</a>';
    if(item.type==='webhook')controls+=button('test','测试与记录');
    if(connections && data.manageConnections && ['wecom','webhook'].includes(item.type))controls+=button('connection','配置连接');
    if(!connections && !p && item.type!=='a2a' && data.manageConnections)controls+=button('edit','编辑规则')+button('remove','移除规则');
    if(p && data.manageSchedules){
      if(!ended){
        controls+=button('destination','发送目标');
        if(defs.length)controls+=button('bind',p.definitionId?'更换模板':'绑定模板');
      }
      controls+=button('remove','删除计划');
    }
    if((connections && data.manageConnections || p && data.manageSchedules) && !ended && !p?.workspaceIssue){
      const enabled=p?p.enabled:item.connection.enabled;
      controls+='<button type="button" role="switch" aria-label="'+esc(title+' 启用'+(p?'计划':'连接'))+'" aria-checked="'+enabled+'" class="source-switch" data-action="switch" data-row="'+i+'"><span></span>启用</button>';
    }
    const status=p?.workspaceIssue?'工作区不可用':!connections && !p?(item.connection.enabled?'已配置':'连接已停用'):sourceStates[item.status];
    return '<li class="channel-row schedule-row source-entry"><div class="channel-identity"><small>'+esc(kind)+'</small><strong>'+esc(title)+'</strong><small>'+esc(summary)+'</small></div><span class="channel-status" data-status="'+esc(item.status)+'">'+esc(status)+'</span><div class="source-actions">'+controls+'</div></li>';
  }).join('');
  if(!$('#source-view',app))app.innerHTML='<section id="source-view"></section>';
  paintHTML($('#source-view',app),header+(html?'<ul class="panel channel-list">'+html+'</ul>':catalogEmpty(connections?'暂无连接':'暂无触发规则',connections?'添加企微或 Webhook 连接，供规则使用。':'新建规则，选择任务的触发条件。')));
  const trigger=$('#add-source',app);
  if(trigger)trigger.onclick=()=>{
    const choices=[];
    if(!connections && data.manageSchedules)choices.push(['定时计划','按指定时间或间隔执行任务',()=>newSchedule(trigger,defs,bots,data.manageConnections)]);
    if(data.manageConnections)for(const [k,name,note] of [['wecom','企微消息','收到群内 @ 或私聊消息时执行'],['webhook','Webhook 事件','收到匹配的业务事件时执行']]){
      choices.push(connections?[sourceTypes[k],k==='wecom'?'配置机器人身份和凭证':'配置业务系统的入站凭证',()=>editConnection(null,trigger,k)]:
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
        return showCardDialog({title:p?'删除定时计划':'移除触发规则',description:'停止「'+title+'」后续触发，已创建的任务仍可查看。',confirm:p?'删除计划':'移除规则',pending:'处理中…',submit:remove},b);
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
