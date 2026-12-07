function newSchedule(trigger,definitions = [], bots=[], canCreate=false) {
  const dialog = document.createElement('dialog');
  dialog.className = 'card-dialog role-editor schedule-dialog schedule-editor';
  dialog.setAttribute('aria-labelledby','schedule-title');
  dialog.innerHTML = `<form>
    <header><h2 id="schedule-title">${uiText("新建定时计划")}</h2></header>
    <div class="role-editor-body">
      <div class="role-field-pair schedule-identity">
        <div><label for="plan-name">${uiText("任务名称")}</label><input id="plan-name" required maxlength="80" autocomplete="off"></div>
        ${workspaceField({source:true})}
      </div>
      <div ${definitions.length ? '' : 'hidden'}>${definitionChoice(definitions)}</div>
      <div class="schedule-instruction"><label for="plan-prompt">${uiText("任务指令")}</label>
        <textarea id="plan-prompt" required maxlength="16000" rows="3"></textarea></div>
      <fieldset class="role-execution">
        <legend>${uiText("执行时间")}</legend>
        <div class="role-field-pair schedule-timing">
          <div><label for="plan-repeat">${uiText("重复方式")}</label><select id="plan-repeat"><option value="0">${uiText("仅一次")}</option><option value="60">${uiText("每小时")}</option><option value="1440">${uiText("每 24 小时")}</option><option value="10080">${uiText("每 7 天")}</option><option value="custom">${uiText("自定义间隔")}</option></select></div>
          <div id="plan-start-field"><label for="plan-start-picker">${uiText("执行时间")} <small>${uiText("本地时间")}</small></label>
            <div class="schedule-datetime">
              <input type="hidden" id="plan-start">
              <button type="button" class="schedule-date-trigger" id="plan-start-picker" aria-haspopup="dialog">
                <span>${uiText("选择日期和时间")}</span>
                <svg aria-hidden="true" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"><rect x="3" y="5" width="18" height="16" rx="3"/><path d="M7 3v4m10-4v4M3 11h18"/></svg>
              </button>
            </div></div>
          <div id="plan-interval-field" hidden><label for="plan-interval">${uiText("间隔分钟数")}</label><input id="plan-interval" type="number" step="1" min="1" max="525600" value="30" disabled required></div>
          <div id="plan-overlap-field" hidden><label for="plan-overlap">${uiText("上次执行尚未完成时")}</label><select id="plan-overlap"><option value="queue">${uiText("排队，按顺序执行")}</option><option value="skip">${uiText("跳过本次触发")}</option></select></div>
        </div>
      </fieldset>
      ${destinationFields(true)}
    </div>
    <footer><p class="action-error" role="alert"></p><div class="dialog-actions"><button type="button" class="card-action">${uiText("取消")}</button><button type="submit" class="card-action primary">${uiText("创建计划")}</button></div></footer>
    </form>`;
  const form = $('form',dialog), repeat = $('#plan-repeat',dialog), interval = $('#plan-interval',dialog);
  const destination=bindDestination(dialog,bots,null,canCreate);
  const workspace = bindWorkspaceField(dialog);
  const choice = bindDefinitionChoice(dialog,'#plan-prompt');
  const cancel = $('.dialog-actions button[type=button]',dialog), submit = $('button[type=submit]',dialog);
  const start = $('#plan-start',dialog);
  const dateButton = $('#plan-start-picker',dialog);
  dateButton.onclick = () => openScheduleCalendar(dateButton,start.value,value => {
    start.value = value;
    $('span',dateButton).textContent = value ? value.replace('T',' ') : uiText("选择日期和时间");
    dateButton.classList.toggle('is-set',!!value);
    $('.action-error',dialog).textContent = '';
  });
  repeat.onchange = () => {
    start.disabled = $('#plan-start-field',dialog).hidden = repeat.value !== '0';
    $('.action-error',dialog).textContent = '';
    $('#plan-overlap-field',dialog).hidden = repeat.value === '0';
    interval.disabled = repeat.value !== 'custom';
    $('#plan-interval-field',dialog).hidden = interval.disabled;
  };
  const leave = () => dialog.close();
  cancel.onclick = leave;
  dialog.oncancel = event => { if (submit.disabled) event.preventDefault(); };
  dialog.onclose = () => {
    window.removeEventListener('hashchange',leave);
    dialog.remove();
    if (trigger.isConnected) trigger.focus();
  };
  form.onsubmit = async event => {
    event.preventDefault();
    if (submit.disabled || !form.reportValidity()) return;
    const nextAt = start.disabled ? undefined : new Date(start.value).getTime()/1000;
    const error = $('.action-error',dialog);
    if (!start.disabled && (!Number.isFinite(nextAt) || nextAt<=Date.now()/1000)) { error.textContent=uiText("请选择晚于现在的执行时间"); dateButton.focus(); return; }
    submit.disabled = cancel.disabled = true;
    try {
      await mutateCard('/api/sources/schedules','POST',{destination:destination(),workspaceId:await workspace(),title:$('#plan-name',dialog).value.trim(),definitionId:choice.value,prompt:choice.value?'':$('#plan-prompt',dialog).value.trim(),nextAt,
        skipIfBusy:repeat.value!=='0' && $('#plan-overlap',dialog).value==='skip',
        intervalMinutes:Number(repeat.value === 'custom' ? interval.value : repeat.value)});
      if (dialog.open) dialog.close();
      if (location.hash === '#/sources') await renderSources();
    } catch (e) { error.textContent=e.message; }
    finally { submit.disabled = cancel.disabled = false; }
  };
  window.addEventListener('hashchange',leave,{once:true});
  document.body.append(dialog);
  dialog.showModal();
  $('#plan-name',dialog).focus();
}

function openScheduleCalendar(trigger, value, commit) {
  const weekday = new Intl.DateTimeFormat(uiLocale, {weekday:'short'});
  const monthLabel = new Intl.DateTimeFormat(uiLocale, {year:'numeric', month:'long'});
  // The grid starts on Monday. January 1, 2024 was a Monday.
  const weekdays = Array.from({length:7}, (_, i) => weekday.format(new Date(2024, 0, 1+i)));
  const pad = number => String(number).padStart(2,'0');
  const dateKey = date => date.getFullYear()+'-'+pad(date.getMonth()+1)+'-'+pad(date.getDate());
  const today = new Date();
  const initial = value ? new Date(value) : new Date(Math.ceil((today.getTime()+3600000)/300000)*300000);
  let selected = new Date(initial.getFullYear(),initial.getMonth(),initial.getDate());
  const firstDay = new Date(today.getFullYear(),today.getMonth(),today.getDate());
  const panel = document.createElement('dialog');
  panel.className = 'card-dialog schedule-calendar';
  panel.setAttribute('aria-labelledby','schedule-calendar-title');
  panel.innerHTML = `<h2 id="schedule-calendar-title">${uiText("选择日期和时间")}</h2>
    <div class="calendar-month">
      <strong aria-live="polite"></strong>
      <button type="button" data-prev aria-label="${uiText("上个月")}"></button>
      <button type="button" data-next aria-label="${uiText("下个月")}"></button>
    </div>
    <div class="calendar-week" aria-hidden="true">${weekdays.map(day=>'<span>'+day+'</span>').join('')}</div>
    <div class="calendar-days" role="group" aria-label="${uiText("日期")}"></div>
    <div class="calendar-time"><span>${uiText("本地时间")}</span>
      <div class="calendar-clock" role="group" aria-label="${uiText("本地时间")}">
        <input aria-label="${uiText("小时")}" inputmode="numeric" maxlength="2" autocomplete="off" required pattern="([01]?[0-9]|2[0-3])">
        <span aria-hidden="true">:</span>
        <input aria-label="${uiText("分钟")}" inputmode="numeric" maxlength="2" autocomplete="off" required pattern="[0-5]?[0-9]">
      </div>
    </div>
    <p class="action-error" role="alert"></p>
    <div class="dialog-actions"><button type="button" class="calendar-clear" ${value?'':'hidden'}>${uiText("清除")}</button>
      <button type="button" class="card-action" data-cancel>${uiText("取消")}</button>
      <button type="button" class="card-action primary" data-confirm>${uiText("确定")}</button></div>`;
  const days = $('.calendar-days',panel), error = $('.action-error',panel);
  const [hours,minutes] = panel.querySelectorAll('.calendar-clock input');
  hours.value=pad(initial.getHours());
  minutes.value=pad(initial.getMinutes());
  for(const field of [hours,minutes]){
    field.onfocus=()=>field.select();
    field.oninput=()=>{error.textContent='';field.removeAttribute('aria-invalid');};
    field.onblur=()=>{if(field.validity.valid)field.value=pad(field.value);};
  }
  function draw(focusDay) {
    const year = selected.getFullYear(), month = selected.getMonth();
    $('.calendar-month strong',panel).textContent = monthLabel.format(selected);
    $('[data-prev]',panel).disabled = new Date(year,month,1) <= new Date(firstDay.getFullYear(),firstDay.getMonth(),1);
    const offset = (new Date(year,month,1).getDay()+6)%7;
    days.replaceChildren();
    for(let n=1;n<=new Date(year,month+1,0).getDate();n++){
      const date=new Date(year,month,n), button=document.createElement('button');
      button.type='button';
      button.textContent=n;
      if(n===1)button.style.gridColumnStart=offset+1;
      button.disabled=date<firstDay;
      if(date.getTime()===firstDay.getTime())button.setAttribute('aria-current','date');
      const active=n===selected.getDate();
      button.setAttribute('aria-label',dateKey(date));
      button.setAttribute('aria-pressed',String(active));
      button.tabIndex=active?0:-1;
      button.onclick=()=>choose(date,true);
      days.append(button);
    }
    if(focusDay)days.querySelector('[aria-pressed=true]').focus();
  }
  function choose(date,focusDay) {
    selected=date<firstDay?new Date(firstDay):date;
    error.textContent='';
    draw(focusDay);
  }
  function turnMonth(delta,focusDay) {
    const year=selected.getFullYear(),month=selected.getMonth()+delta;
    const day=Math.min(selected.getDate(),new Date(year,month+1,0).getDate());
    choose(new Date(year,month,day),focusDay);
  }
  days.onkeydown=event=>{
    const step={ArrowLeft:-1,ArrowRight:1,ArrowUp:-7,ArrowDown:7}[event.key];
    if(step){
      event.preventDefault();
      choose(new Date(selected.getFullYear(),selected.getMonth(),selected.getDate()+step),true);
    }else if(event.key==='PageUp'||event.key==='PageDown'){
      event.preventDefault();turnMonth(event.key==='PageUp'?-1:1,true);
    }
  };
  $('[data-prev]',panel).onclick=()=>turnMonth(-1,false);
  $('[data-next]',panel).onclick=()=>turnMonth(1,false);
  const close=()=>panel.close();
  $('[data-cancel]',panel).onclick=close;
  $('.calendar-clear',panel).onclick=()=>{commit('');close();};
  $('[data-confirm]',panel).onclick=()=>{
    for(const field of [hours,minutes]){
      if(!field.validity.valid){
        error.textContent=field===hours?uiText("小时请输入 0 至 23。"):uiText("分钟请输入 0 至 59。");
        field.setAttribute('aria-invalid','true');
        field.focus();
        return;
      }
    }
    const local=dateKey(selected)+'T'+pad(hours.value)+':'+pad(minutes.value);
    const at=new Date(local);
    if(dateKey(at)!==dateKey(selected)||at.getHours()!==Number(hours.value)||at.getMinutes()!==Number(minutes.value)){
      error.textContent=uiText("该本地时间不存在，请重新选择。");return;
    }
    if(at.getTime()<=Date.now()){error.textContent=uiText("请选择晚于现在的时间。");return;}
    commit(local);close();
  };
  panel.onclose=()=>{
    window.removeEventListener('hashchange',close);
    panel.remove();
    if(trigger.closest('dialog')?.open)trigger.focus();
  };
  window.addEventListener('hashchange',close,{once:true});
  if(selected<firstDay)selected=new Date(firstDay);
  document.body.append(panel);
  draw(false);panel.showModal();days.querySelector('[aria-pressed=true]').focus();
}

function destinationFields(compact = false){
 const heading = compact ? `<label for="delivery-bot">${uiText("结果发送到")}</label>` :
   `<legend>${uiText("结果发送到")}</legend><label for="delivery-bot">${uiText("发送方式")}</label>`;
 const wrapper = compact ? 'div' : 'fieldset';
 return '<'+wrapper+' class="'+(compact?'schedule-delivery':'role-options plan-delivery')+'">'+heading+`<select id="delivery-bot"></select><div data-recipient hidden><label for="delivery-user">${uiText("企微私聊")}</label><select id="delivery-user"></select><small role="status"></small><button type="button" class="card-action" data-refresh-users>${uiText("刷新私聊")}</button></div></`+wrapper+'>';
}

function bindDestination(dialog,bots,initial,canCreate){
 const bot=$('#delivery-bot',dialog),group=$('[data-recipient]',dialog),user=$('#delivery-user',group),status=$('small',group);
 const connections=[...bots];
 function populate(id){
   bot.replaceChildren(new Option(uiText("仅后台"),''));
   connections.forEach(c=>bot.add(new Option(`${uiText("企微 ·")} `+(c.names?.[0] || c.id)+(c.enabled===false?uiText("（已停用）"):''),c.id)));
   // Bot IDs are opaque. Use a dedicated option marker for the create action.
   if(canCreate){const add=new Option(uiText("＋ 新建企微连接…"),'');add.dataset.create='true';bot.add(add);}
   bot.value=id || '';
 }
 let request=0,previous=initial?.bot || '';
 async function loadUsers(preferred){
   const n=++request,id=bot.value;group.hidden=!id;user.disabled=true;user.required=!!id;user.replaceChildren();
   if(!id)return;
   status.textContent=uiText("正在读取私聊…");
   try{
     const rows=await api('/api/sources/connections/wecom/'+encodeURIComponent(id)+'/recipients');
     if(n!==request || !dialog.isConnected && !dialog.open)return;
     user.add(new Option(uiText("选择收件人"),''));
     rows.forEach(r=>user.add(new Option(r.name?r.name+' · '+r.user:r.user,r.user)));
     if(preferred && rows.some(r=>r.user===preferred))user.value=preferred;
     user.disabled=!rows.length;status.textContent=rows.length?'':uiText("请先给这个机器人发一条私聊消息，然后刷新。");
   }catch{if(n===request)status.textContent=uiText("读取失败，请刷新重试。");}
 }
 populate(previous);
 if(initial && !connections.some(c=>c.id===initial.bot)){bot.add(new Option(initial.bot+uiText("（连接不可用）"),initial.bot));bot.value=initial.bot;}
 bot.onchange=()=>{
   if(bot.selectedOptions[0]?.dataset.create){
     bot.value=previous;
     editConnection(null,bot,'wecom',connection=>{
       if(!dialog.open)return;
       connections.push(connection);populate(connection.id);previous=connection.id;loadUsers();
       renderSources();
     });return;
   }
   previous=bot.value;loadUsers();
 };
 $('[data-refresh-users]',group).onclick=()=>loadUsers(user.value);
 loadUsers(initial?.user);
 return ()=>{if(!bot.value)return null;if(user.disabled || !user.value)throw new Error(uiText("请选择一个已知企微私聊。"));return {bot:bot.value,user:user.value};};
}

function openScheduleTrial(trigger,plan){
  const dialog=document.createElement('dialog');
  dialog.className='card-dialog channel-dialog schedule-dialog';
  dialog.setAttribute('aria-labelledby','trial-title');
  dialog.innerHTML=`<form><h2 id="trial-title">${uiText("试跑 ·")} `+esc(plan.title)+'</h2>'+
    `<label for="trial-time">${uiText("模拟触发时间（本地时间）")}</label><input id="trial-time" type="datetime-local" step="1" required>`+
    `<div data-preview aria-live="polite"></div><p class="page-note">${uiText("试跑会调用模型和工具，可能修改上述目录中的文件。样稿仅保存在后台。")}</p>`+
    `<p class="action-error" role="alert"></p><div class="dialog-actions"><button type="button" class="card-action" data-close>${uiText("取消")}</button>`+
    `<button type="button" class="card-action" data-refresh hidden>${uiText("刷新预览")}</button><button type="submit" class="card-action primary" disabled>${uiText("开始试跑")}</button></div></form>`;
  const input=$('#trial-time',dialog),host=$('[data-preview]',dialog),error=$('.action-error',dialog);
  const submit=$('[type=submit]',dialog),cancel=$('[data-close]',dialog),refresh=$('[data-refresh]',dialog);
  const base='/api/sources/schedules/'+encodeURIComponent(plan.id)+'/trial';
  const initial=new Date(plan.nextAt*1000);
  input.value=new Date(initial.getTime()-initial.getTimezoneOffset()*60000).toISOString().slice(0,19);
  let preview=null,sequence=0,busy=false,requestId=newRunRequestId();
  const origin=location.hash, leave=()=>dialog.close();
  const timestamp=()=>Math.floor(new Date(input.value).getTime()/1000);
  async function loadPreview(){
    const seq=++sequence;
    preview=null;submit.disabled=true;refresh.hidden=true;error.textContent='';host.replaceChildren();
    if(!input.value || !input.validity.valid)return;
    host.textContent=uiText("正在核对试跑配置…");
    try {
      const data=await api(base+'?at='+timestamp());
      if(seq!==sequence || !dialog.open)return;
      const policy=data.approval==='deny'?uiText("拒绝所有审批请求"):data.approval==='allowlist'?`${uiText("仅批准")} `+data.allowedTools:uiText("自动批准工具审批请求");
      const facts=[[uiText("计划时间"),data.localTime],[uiText("工作区"),data.workspacePath],[uiText("执行角色"),data.role],[uiText("模型"),data.model || uiText("NekoCode 默认模型")],[uiText("工具审批"),policy]];
      if(data.template)facts.push([uiText("任务模板"),data.template+' · v'+data.version]);
      host.innerHTML='<dl class="trial-facts">'+facts.map(([key,value])=>'<dt>'+key+'</dt><dd>'+esc(value)+'</dd>').join('')+'</dl>'+
        `<details class="handoff-material"><summary>${uiText("查看任务指令")}</summary><pre>`+esc(data.instruction)+'</pre></details>';
      preview=data;submit.disabled=false;
    }catch(e){if(seq===sequence && dialog.open){host.replaceChildren();error.textContent=e.message;refresh.hidden=false;}}
  }
  input.oninput=()=>{requestId=newRunRequestId();loadPreview();};
  refresh.onclick=()=>{requestId=newRunRequestId();loadPreview();};
  cancel.onclick=leave;
  dialog.oncancel=e=>{if(busy)e.preventDefault();};
  dialog.onclose=()=>{sequence++;dialog.remove();window.removeEventListener('hashchange',leave);if(trigger.isConnected)trigger.focus();};
  $('form',dialog).onsubmit=async e=>{
    e.preventDefault();
    if(busy || submit.disabled || !preview || preview.at!==timestamp())return;
    busy=true;input.disabled=cancel.disabled=submit.disabled=true;submit.textContent=uiText("正在提交…");error.textContent='';
    try{
      const run=await mutateCard(base,'POST',{requestId,at:preview.at,revision:preview.revision});
      if(dialog.open && location.hash===origin){leave();location.hash=resultLink(run.cardKey,run);}
    }catch(e){
      if(dialog.open){
        error.textContent=e.message;
        if(e.status===409){preview=null;refresh.hidden=false;}
      }
    }finally{
      busy=false;input.disabled=cancel.disabled=false;submit.disabled=!preview;submit.textContent=uiText("开始试跑");
    }
  };
  document.body.append(dialog);dialog.showModal();window.addEventListener('hashchange',leave,{once:true});
  input.focus();loadPreview();
}

function editPlanDestination(trigger,plan,bots,canCreate){
 let read;
 const dialog=sourceDialog(uiText("修改发送目标"),trigger,'<p class="page-note">'+esc(plan.title)+` ${uiText("· 从下次触发起生效")}</p>`+destinationFields(),
  async()=>mutateCard('/api/sources/schedules/'+encodeURIComponent(plan.id)+'/destination','PUT',{destination:read()}),renderSources);
 read=bindDestination(dialog,bots,plan.destination,canCreate);
}
