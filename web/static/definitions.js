let definitionRequest = 0;

function newRunRequestId() {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  bytes[6] = (bytes[6] & 15) | 64;
  bytes[8] = (bytes[8] & 63) | 128;
  const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('');
  return [hex.slice(0,8), hex.slice(8,12), hex.slice(12,16), hex.slice(16,20), hex.slice(20)].join('-');
}

function definitionChoice(definitions, selected = '', id = 'source-definition') {
  return '<label for="'+id+`">${uiText("任务模板")}</label><select id="`+id+`"><option value="">${uiText("直接填写任务指令")}</option>`+
    definitions.map(d=>'<option value="'+esc(d.id)+'" '+(d.id===selected?'selected':'')+'>'+esc(d.title)+' · v'+d.version+'</option>').join('')+'</select>';
}

function bindDefinitionChoice(dialog, field, selector = '#source-definition') {
  const select = $(selector,dialog);
  const instruction = $(field,dialog);
  const label = dialog.querySelector('label[for="'+instruction.id+'"]');
  select.onchange = () => { instruction.disabled = instruction.hidden = label.hidden = !!select.value; };
  select.onchange();
  return select;
}

function catalogIssues(catalog) {
  return Object.entries(catalog.errors || {}).map(([id,message])=>id+' · '+message);
}

function roleDirectory(roles, catalog, writable) {
  const packages=new Map((catalog.roles || []).filter(r=>r.main).map(pkg=>[pkg.id,pkg]));
  const bound=new Set(roles.map(role=>role.package));
  const canCheck=!catalog.error && !catalogIssues(catalog).length;
  const entries=roles.map((role,i)=>({role,i}));
  for(const pkg of packages.values()){
    if(!bound.has(pkg.id))entries.push({role:{name:pkg.id.split('/')[1],package:pkg.id}});
  }
  const groups = {[uiText("系统角色")]:[], [uiText("用户角色")]:[], [uiText("Super Agent 内置角色")]:[]};
  for(const entry of entries){
    const {role}=entry;
    const group=(role.id==='default' || role.package?.startsWith('builtin/'))?uiText("系统角色"):uiText("用户角色");
    groups[group].push(entry);
  }
  for(const profile of (catalog.roles || []).filter(r=>!r.main)){
    groups[uiText("Super Agent 内置角色")].push({delegate:true,role:{name:profile.id.split('/').pop(),package:profile.id,description:profile.description}});
  }
  function renderRow({role,i,delegate}){
    const name=esc(role.id==='default' ? uiText(role.name) : role.name);
    const pkg=packages.get(role.package);
    let note=delegate?role.description:pkg?.description || '';
    const delegateBinding=!delegate && catalog.roles?.some(p=>!p.main && p.id===role.package);
    const missing=!delegate && !delegateBinding && role.package && !pkg && canCheck;
    if(delegateBinding)note=uiText("此包仅限 Super 委托，请更换角色配置绑定的包。");
    if(missing)note=uiText("当前角色目录未发现该包");
    const status=delegate?uiText("仅限 Super 委托"):role.id!=='default' && role.inUse?uiText("配置已被引用"):'';
    if(role.id==='default' && !note)note=uiText("使用当前对话模型和任务来源的审批策略。");
    const settings=[];
    if(role.model)settings.push(`${uiText("模型 ·")} `+esc(role.model));
    if(role.approval==='deny')settings.push(uiText("审批 · 拒绝请求"));
    if(role.approval==='allowlist')settings.push(uiText("审批 · 仅批准指定工具")+(role.allowedTools?' <code>'+esc(role.allowedTools)+'</code>':''));
    const template=missing || delegateBinding?'':`<button type="button" class="card-action" data-template-role="${esc(role.id || role.package)}" aria-label="${uiText("用 {name} 创建模板",{name})}">${uiText("创建模板")}</button>`;
    const manifest=pkg?.source==='user' ?
      `<button type="button" class="card-action" data-role-manifest="${esc(pkg.id.split('/')[1])}">${uiText("编辑角色 YAML")}</button><button type="button" class="card-action" data-remove-manifest="${esc(pkg.id.split('/')[1])}">${uiText("删除角色包")}</button>` : '';
    const profile=missing || delegateBinding?'':`<button type="button" class="card-action" data-new-role-profile="${esc(role.package || '')}">${uiText("新建运行配置")}</button>`;
    const edit=i!==undefined && role.id!=='default' && !role.inUse ? `
      <button type="button" class="card-action" data-role-edit="${i}">${uiText("编辑运行配置")}</button>
      <button type="button" class="card-action" data-role-delete="${i}">${uiText("移除运行配置")}</button>`:'';
    const actions=writable && !delegate && (manifest || template || edit) ? `<details class="role-more" name="role-actions">
      <summary aria-label="${uiText("{name} 的更多操作",{name})}" title="${uiText("角色操作")}">
        <svg width="20" height="20" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true" focusable="false">
          <circle cx="4" cy="10" r="1.75"/><circle cx="10" cy="10" r="1.75"/><circle cx="16" cy="10" r="1.75"/>
        </svg>
      </summary>
      <div>${manifest}${template}${profile}${edit}</div></details>`:'';
    return `<li class="role-row">
      <div class="role-identity">
        <div class="role-name"><strong>${name}</strong>${status?'<span class="role-status">'+status+'</span>':''}</div>
        ${role.package?'<code class="role-package-id">'+esc(role.package)+'</code>':''}
      </div>
      ${note || role.instruction || settings.length ? `<div class="role-info">
        ${note?'<p class="role-description">'+esc(note)+'</p>':''}
        ${role.instruction?`<details class="role-duties-note"><summary>${uiText("角色职责")}</summary><p>`+esc(role.instruction)+'</p></details>':''}
        ${settings.length?'<div class="role-settings">'+settings.map(x=>'<span>'+x+'</span>').join('')+'</div>':''}
      </div>` : ''}
      ${actions}</li>`;
  }
  const sections=Object.entries(groups).filter(([,items])=>items.length).map(([label,items])=>{
    items.sort(({role:a},{role:b})=>Number(b.id==='default')-Number(a.id==='default') || a.name.localeCompare(b.name,uiLocale));
    const packagesInGroup=new Set(items.filter(({role,delegate})=>delegate || packages.has(role.package)).map(({role})=>role.package));
    const configurations=items.filter(({role,i})=>i!==undefined && role.id!=='default').length;
    const counts=[packagesInGroup.size+` ${uiText("个角色包")}`,configurations+` ${uiText("项配置")}`].join(' · ');
    return `<section class="role-section"><h3>${label}<span title="${counts}" aria-label="${items.length} ${uiText("个角色，")}${counts}">${items.length}</span></h3>
      <ul class="role-list">${items.map(renderRow).join('')}</ul></section>`;
  });
  return sections.length ? '<div class="role-directory">'+sections.join('')+'</div>' : '';
}

async function renderRoleDirectory(app,data,current) {
  app.insertAdjacentHTML('beforeend','<div id="role-results" aria-busy="true"></div><p id="role-scan-status" class="role-scope-note" role="status"></p>');
  const results=$('#role-results',app),status=$('#role-scan-status',app);
  results.onfocusout=e=>{
    const more=e.target.closest('.role-more[open]');
    if(more && !more.contains(e.relatedTarget))more.open=false;
  };
  results.onkeydown=e=>{
    const more=e.target.closest('.role-more[open]');
    if(e.key==='Escape' && more){more.open=false;more.querySelector('summary').focus();e.preventDefault();}
  };
  const openRole=(button,role=null)=>definitionForm(button,data.roles,role,true);
  if(data.writable){
    $('#new-role',app).onclick=e=>editRoleManifest(e.currentTarget,'','',load);
  }
  let generation=0;
  async function load(){
    const request=++generation;
    results.innerHTML='';
    results.setAttribute('aria-busy','true');
    status.textContent=uiText("正在读取角色目录…");
    const catalog=await api('/api/role-packages')
      .catch(err=>({error:err.message || uiText("读取角色目录失败")}));
    if(!current() || request!==generation)return;
    results.innerHTML=roleDirectory(data.roles,catalog,data.writable);
    results.setAttribute('aria-busy','false');
    const notices=[catalog.error,...catalogIssues(catalog)].filter(Boolean);
    status.textContent=notices.join(' ');
    if(!data.writable)return;
    for(const b of results.querySelectorAll('[data-template-role]'))b.onclick=()=>definitionForm(closeMore(b),data.roles,null,false,b.dataset.templateRole);
    function closeMore(button){
      const details=button.closest('details');
      details.open=false;
      const trigger=details.querySelector('summary');
      trigger.focus();
      return trigger;
    }
    for(const b of results.querySelectorAll('[data-role-manifest]'))b.onclick=()=>{
      const pkg='user/'+b.dataset.roleManifest;
      editRoleManifest(closeMore(b),pkg,'',load);
    };
    for(const b of results.querySelectorAll('[data-remove-manifest]'))b.onclick=async()=>{
      const pkg='user/'+b.dataset.removeManifest, trigger=closeMore(b);
      try{
        const {version}=await api(manifestURL(pkg));
        if(!current())return;
        showCardDialog({title:uiText("删除角色包「")+pkg+uiText('」'),description:uiText("角色将从全局列表移除，包文件会移入 ~/.nekocode/removed-roles。"),confirm:uiText("删除角色包"),pending:uiText("删除中…"),
          submit:()=>mutateCard(manifestURL(pkg),'DELETE',{version})},trigger);
      }catch(e){if(current())status.textContent=e.message;}
    };
    for(const b of results.querySelectorAll('[data-new-role-profile]'))b.onclick=()=>definitionForm(closeMore(b),data.roles,null,true,b.dataset.newRoleProfile);
    for(const b of results.querySelectorAll('[data-role-edit]'))b.onclick=()=>openRole(closeMore(b),data.roles[Number(b.dataset.roleEdit)]);
    for(const b of results.querySelectorAll('[data-role-delete]'))b.onclick=()=>{
      const role=data.roles[Number(b.dataset.roleDelete)];
      const description=role.package?`${uiText("将移除 Dispatch 中的此项配置。NekoCode 角色包")} `+role.package+` ${uiText("独立保存。")}`:uiText("此角色配置将从 Dispatch 的模板角色列表移除。");
      showCardDialog({title:uiText("移除运行配置「")+role.name+uiText('」'),description,confirm:uiText("移除配置"),pending:uiText("移除中…"),
        submit:()=>mutateCard('/api/agent-roles/'+encodeURIComponent(role.id),'DELETE')},closeMore(b));
    };
  }
  await load();
}

async function renderDefinitions(id = '') {
  const roleView = id === 'roles';
  const target = location.hash, request = ++definitionRequest;
  const current = () => location.hash === target && request === definitionRequest;
  let data,runs;
  try {
    [data,runs] = await Promise.all([
      api('/api/definitions'),
      id && !roleView ? api('/api/definitions/'+encodeURIComponent(id)+'/runs') : []
    ]);
  } catch(e) { if (current()) $('#app').innerHTML = pageError(uiText("任务模板"),e); return; }
  if (!current()) return;
  const app = $('#app');
  if (id && !roleView) {
    const d = data.definitions.find(row=>row.id===id);
    if (!d) { app.textContent=uiText("任务模板不存在"); return; }
    const endpoint = '/api/definitions/'+encodeURIComponent(id)+'/runs';
    app.innerHTML=pageHeading(d.title,`<a class="backlink" href="#/definitions">${uiText("返回任务模板")}</a>`)+
      '<div class="panel definition-config"><strong>v'+d.version+' · '+esc(d.agentId==='default' ? uiText(d.agentName) : d.agentName)+'</strong><pre>'+esc(d.instruction)+'</pre></div>'+
      `<div class="section-heading"><h2>${uiText("执行记录")}</h2><button class="card-action" id="refresh-runs">${uiText("刷新")}</button></div><div id="definition-runs"></div>`;
    $('#refresh-runs',app).onclick = () => renderDefinitions(id);
    const paint = rows => rows.map(r=>'<details class="panel definition-config"><summary>'+esc(new Date(r.at*1000).toLocaleString(uiLocale))+' · '+esc(({manual:uiText("手动"),schedule:uiText("定时"),trial:uiText("试跑"),webhook:'Webhook',a2a:'A2A'})[r.trigger] || r.trigger)+' · v'+r.version+' · '+esc(executionStates[r.status] || r.status)+'</summary>'+
      `<p>${uiText("激活点")} `+esc(r.triggerId)+' · '+esc(r.agentId==='default' ? uiText(r.agentName) : r.agentName)+'</p><strong>'+esc(r.title)+'</strong><pre>'+esc(r.instruction)+'</pre>'+
      (r.agentInstruction?`<small>${uiText("角色指令")}</small><pre>`+esc(r.agentInstruction)+'</pre>':'')+(r.cardKey?'<a class="backlink" href="'+resultLink(r.cardKey,{id:r.executionId})+`">${uiText("查看执行结果")}</a> `:'')+(r.route?'<a class="backlink" href="#/session/'+encodeURIComponent(r.route)+`">${uiText("打开执行对话")}</a>`:'')+'</details>').join('');
    const list=$('#definition-runs',app);
    list.innerHTML=runs.length?paint(runs):`<div class="panel empty">${uiText("暂无执行记录。")}</div>`;
    if(runs.length===30){
      const more=document.createElement('button');more.className='card-action';more.textContent=uiText("更早记录");list.after(more);
      more.onclick=async()=>{more.disabled=true;try{const page=await api(endpoint+'?before='+runs.at(-1).cursor);if(!current())return;list.insertAdjacentHTML('beforeend',paint(page));runs=page;if(page.length<30)more.remove();}
        catch{more.textContent=uiText("读取失败，重试");}finally{more.disabled=false;}};
    }
    return;
  }
  const tabs = `<nav class="catalog-tabs" aria-label="${uiText("模板与角色")}">`+
    '<a href="#/definitions" '+(!roleView?'aria-current="page"':'')+`>${uiText("任务模板")} <span>`+data.definitions.length+'</span></a>'+
    '<a href="#/definitions/roles" '+(roleView?'aria-current="page"':'')+`>${uiText("Agent 角色")}</a></nav>`;
  const create = data.writable ? '<button class="card-action primary catalog-create" id="'+(roleView?'new-role':'new-definition')+'">＋ '+(roleView?uiText("新建角色"):uiText("新建模板"))+'</button>' : '';
  const header = pageHeading(uiText("模板与角色"),create);
  if (!roleView) {
    const rows = data.definitions.map((d,i)=>'<li class="channel-row schedule-row"><div class="channel-identity"><a class="backlink" href="#/definitions/'+encodeURIComponent(d.id)+'">'+esc(d.title)+'</a><small>'+esc(d.agentId==='default' ? uiText(d.agentName) : d.agentName)+' · v'+d.version+'</small></div>'+
    (data.writable?'<button class="card-action" data-edit-definition="'+i+`">${uiText("编辑")}</button><button class="card-action" data-run-definition="`+i+`">${uiText("执行一次")}</button>`:'')+'</li>').join('');
    app.innerHTML=header+tabs+(rows?'<ul class="panel channel-list">'+rows+'</ul>':catalogEmpty(uiText("暂无任务模板"),uiText("模板保存执行角色与指令，可供手动运行、定时计划和 Webhook 共用。")));
  } else {
    app.innerHTML=header+tabs;
    return renderRoleDirectory(app,data,current);
  }
  if (!data.writable) return;
  $('#new-definition',app).onclick=e=>definitionForm(e.currentTarget,data.roles,null,false);
  for(const b of app.querySelectorAll('[data-edit-definition]')) b.onclick=()=>definitionForm(b,data.roles,data.definitions[Number(b.dataset.editDefinition)],false);
  for(const b of app.querySelectorAll('[data-run-definition]')) b.onclick=()=>{
    const d=data.definitions[Number(b.dataset.runDefinition)],requestId=newRunRequestId();
    showCardDialog({title:uiText("执行「")+d.title+uiText('」'),description:uiText("使用当前模板创建一次执行。"),confirm:uiText("执行"),pending:uiText("提交中…"),submit:async()=>{
      await mutateCard('/api/definitions/'+d.id+'/runs','POST',{requestId});return '#/definitions/'+d.id;
    }},b);
  };
}

function roleEditorFields() {
  return `<div class="role-editor-body">
    <div><label for="def-title">${uiText("角色名称")}</label><input id="def-title" required maxlength="80"></div>
    <div><label for="role-package-choice">${uiText("启动时使用的角色包")} <small>${uiText("可选")}</small></label>
      <select id="role-package-choice" aria-describedby="package-status"></select>
      <small id="package-status" role="status"></small>
    </div>
    <div class="role-duties">
      <button class="role-disclosure" id="role-instruction-toggle" type="button" aria-controls="role-instruction-field" aria-expanded="false" hidden>${uiText("补充角色职责")}</button>
      <div id="role-instruction-field"><label for="def-instruction">${uiText("角色职责与工作方式")}</label><textarea id="def-instruction" rows="3" maxlength="4000" required></textarea></div>
    </div>
    <fieldset class="role-execution"><legend>${uiText("执行配置")}</legend>
      <div class="role-field-pair">
        <div><label for="role-model">${uiText("模型偏好")}</label><select id="role-model"><option value="">${uiText("沿用对话模型")}</option></select><small id="role-model-status" role="status">${uiText("正在读取模型…")}</small></div>
        <div><label for="role-approval">${uiText("工具审批")}</label><select id="role-approval"><option value="">${uiText("沿用来源策略")}</option><option value="deny">${uiText("拒绝所有审批请求")}</option><option value="allowlist">${uiText("仅批准指定工具")}</option></select></div>
      </div>
      <div id="role-tools-field" hidden><label for="role-tools">${uiText("可批准的工具名称")}</label><input id="role-tools" placeholder="${uiText("多个名称用空格分隔")}" disabled required><small>${uiText("可批准的工具仍受激活源限制。")}</small></div>
    </fieldset>
  </div>`;
}

async function bindRolePackages(dialog,selected,instruction) {
  const list=$('#role-package-choice',dialog), status=$('#package-status',dialog);
  list.add(new Option(uiText("不绑定角色包"),''));
  if(selected)list.add(new Option(selected,selected,true,true));
  const toggle=$('#role-instruction-toggle',dialog), duties=$('#role-instruction-field',dialog);
  let expanded=Boolean(instruction.value);
  let delegates=new Set();
  function updateDuties() {
    const bound=Boolean(list.value);
    list.setCustomValidity(delegates.has(list.value)?uiText("此角色仅限 Super Agent 委托，请选择其他角色包。"):'');
    instruction.required=!bound;
    toggle.hidden=!bound;
    duties.hidden=bound && !expanded;
    toggle.setAttribute('aria-expanded',String(!duties.hidden));
    $('label',duties).textContent=bound?uiText("补充说明"):uiText("角色职责与工作方式");
  }
  toggle.onclick=()=>{expanded=!expanded;updateDuties();if(expanded)instruction.focus();};
  list.onchange=()=>{
    if(instruction.required && instruction.value)expanded=true;
    updateDuties();
  };
  updateDuties();
  status.textContent=uiText("正在读取角色包…");
  try {
    const catalog=await api('/api/role-packages');
    if(!dialog.open)return;
    delegates=new Set(catalog.roles.filter(r=>!r.main).map(r=>r.id));
    for(const pkg of catalog.roles.filter(r=>r.main && r.id!==selected)){
      const option=new Option(pkg.id,pkg.id);
      option.title=pkg.description || pkg.id;
      list.add(option);
    }
    updateDuties();
    status.textContent=catalogIssues(catalog).join(' ');
  } catch(err){status.textContent=err.message;}
}

function definitionForm(trigger,roles,d=null,role=false,initialPackage='') {
  const dialog=document.createElement('dialog');
  dialog.className='card-dialog channel-dialog schedule-dialog';
  dialog.setAttribute('aria-labelledby','definition-dialog-title');
  const title=role?(d?uiText("编辑运行配置"):uiText("新建运行配置")):d?uiText("编辑任务模板"):uiText("新建任务模板");
  const heading='<h2 id="definition-dialog-title">'+title+'</h2>';
  const actions=`<p class="action-error" role="alert"></p><div class="dialog-actions"><button class="card-action" type="button">${uiText("取消")}</button><button class="card-action primary" type="submit">${uiText("保存")}</button></div>`;
  if(role){
    dialog.classList.add('role-editor');
    dialog.innerHTML='<form><header>'+heading+'</header>'+roleEditorFields()+'<footer>'+actions+'</footer></form>';
  } else {
    // Keep the old role visible until the user explicitly selects a replacement.
    const previous=d && !roles.some(r=>r.id===d.agentId)
      ? '<option value="" disabled>'+esc(d.agentId==='default' ? uiText(d.agentName) : d.agentName)+`${uiText("（工作区角色，请重新选择）")}</option>` : '';
    dialog.innerHTML='<form>'+heading+`<label for="def-title">${uiText("名称")}</label><input id="def-title" required maxlength="80">`+
      `<label for="def-role">${uiText("执行角色")}</label><select id="def-role" required>`+previous+roles.map(a=>'<option value="'+esc(a.id)+'">'+esc(a.id==='default' ? uiText(a.name) : a.name)+'</option>').join('')+'</select>'+
      `<label for="def-instruction">${uiText("任务指令")}</label><textarea id="def-instruction" rows="5" maxlength="16000" required></textarea>`+
      actions+'</form>';
  }
  const name=$('#def-title',dialog),instruction=$('#def-instruction',dialog),submit=$('button[type=submit]',dialog),cancel=$('.dialog-actions button[type=button]',dialog);
  if(d){name.value=role?d.name:d.title;instruction.value=d.instruction || '';if(!role){const select=$('#def-role',dialog); select.value=[...select.options].some(o=>o.value===d.agentId)?d.agentId:'';}}
  if(role){
    const nativeID=/^(builtin|user|project)\//.test(d?.id || '')?d.id:'';
    bindRolePackages(dialog,nativeID || d?.package || initialPackage,instruction);
    if(nativeID)$('#role-package-choice',dialog).disabled=true;
    if(initialPackage){
      const shortName=initialPackage.split('/').pop();
      name.value=roles.some(r=>r.name===shortName)?initialPackage:shortName;
    }
    const model=$('#role-model',dialog), status=$('#role-model-status',dialog);
    if(d?.model) model.add(new Option(d.model,d.model,true,true));
    api('/api/models').then(catalog=>{
      if(!dialog.open)return;
      for(const m of catalog.models || []) if (m.name!==d?.model) model.add(new Option(m.name,m.name));
      status.hidden=true;
    }).catch(()=>{status.textContent=uiText("模型目录暂不可用，可先沿用对话模型。");});
    const approval=$('#role-approval',dialog),tools=$('#role-tools',dialog);
    approval.value=d?.approval || '';tools.value=d?.allowedTools || '';
    approval.onchange=()=>{tools.disabled=approval.value!=='allowlist';$('#role-tools-field',dialog).hidden=tools.disabled;};approval.onchange();
  }
  if(!role){
    const roleSelect=$('#def-role',dialog);
    const selectedRole=roles.find(r=>r.id===initialPackage);
    if(selectedRole)roleSelect.value=selectedRole.id;
    else if(initialPackage)roleSelect.add(new Option(initialPackage,initialPackage,true,true));
    const bound=new Set(roles.map(r=>r.package));
    api('/api/role-packages').then(catalog=>{
      if(!dialog.open)return;
      const available=new Set(catalog.roles.filter(pkg=>pkg.main).map(pkg=>pkg.id));
      for(const option of [...roleSelect.options]){
        const selector=roles.find(r=>r.id===option.value)?.package || (option.value.includes('/')?option.value:'');
        if(selector && !available.has(selector)){
          if(option.selected){
            option.text+=uiText("（当前不可用，请重新选择）");
            option.value='';
            option.disabled=true;
          }else option.remove();
        }
      }
      for(const pkg of catalog.roles.filter(r=>r.main)){
        if(!bound.has(pkg.id) && pkg.id!==initialPackage)roleSelect.add(new Option(pkg.id,pkg.id));
      }
    }).catch(()=>{roleSelect.insertAdjacentHTML('afterend',`<small role="status">${uiText("角色目录暂不可用，可选择已保存的角色。")}</small>`);});
  }
  const leave=()=>dialog.close();cancel.onclick=leave;
  dialog.oncancel=e=>{if(submit.disabled)e.preventDefault();};
  dialog.onclose=()=>{window.removeEventListener('hashchange',leave);dialog.remove();if(trigger.isConnected)trigger.focus();};
  $('form',dialog).onsubmit=async e=>{
    e.preventDefault();if(submit.disabled)return;
    submit.disabled=cancel.disabled=true;
    try{
      if(role)await mutateCard('/api/agent-roles'+(d?'/'+encodeURIComponent(d.id):''),d?'PUT':'POST',{name:name.value,instruction:instruction.value,package:$('#role-package-choice',dialog).value,
        model:$('#role-model',dialog).value,approval:$('#role-approval',dialog).value,allowedTools:$('#role-tools',dialog).disabled?'':$('#role-tools',dialog).value});
      else {
        const saved=await mutateCard('/api/definitions'+(d?'/'+d.id:''),d?'PUT':'POST',{title:name.value,instruction:instruction.value,agentId:$('#def-role',dialog).value,version:d?.version || 0});
        if(dialog.open && initialPackage && saved?.id){dialog.close();location.hash='#/definitions/'+encodeURIComponent(saved.id);return;}
      }
      if(dialog.open)dialog.close();if(location.hash==='#/definitions' || location.hash==='#/definitions/roles')await renderDefinitions(location.hash==='#/definitions/roles'?'roles':'');
    }catch(err){$('.action-error',dialog).textContent=err.message;}
    finally{submit.disabled=cancel.disabled=false;}
  };
  window.addEventListener('hashchange',leave,{once:true});document.body.append(dialog);dialog.showModal();name.focus();
}

function bindPlanDialog(button,item,definitions) {
  const dialog=document.createElement('dialog');
  dialog.className='card-dialog channel-dialog';
  dialog.setAttribute('aria-labelledby','bind-plan-title');
  dialog.innerHTML=`<form><h2 id="bind-plan-title">${uiText("绑定「{title}」",{title:esc(item.title)})}</h2><label for="plan-def">${uiText("以后触发时使用的任务模板")}</label><select id="plan-def">`+
    definitions.map(d=>'<option value="'+esc(d.id)+'">'+esc(d.title)+' · v'+d.version+'</option>').join('')+
    `</select><p class="action-error" role="alert"></p><div class="dialog-actions"><button class="card-action" type="button">${uiText("取消")}</button><button class="card-action primary" type="submit">${uiText("保存")}</button></div></form>`;
  const select=$('select',dialog),save=$('button[type=submit]',dialog),cancel=$('button[type=button]',dialog);
  if (item.schedule.definitionId)select.value=item.schedule.definitionId;
  const leave=()=>dialog.close();cancel.onclick=leave;
  dialog.oncancel=e=>{if(save.disabled)e.preventDefault();};
  dialog.onclose=()=>{window.removeEventListener('hashchange',leave);dialog.remove();if(button.isConnected)button.focus();};
  $('form',dialog).onsubmit=async e=>{
    e.preventDefault();if(save.disabled)return;
    save.disabled=cancel.disabled=true;
    try{await mutateCard('/api/sources/schedules/'+encodeURIComponent(item.id)+'/definition','PUT',{definitionId:select.value});if(dialog.open)dialog.close();if(location.hash==='#/sources')await renderSources();}
    catch(err){$('.action-error',dialog).textContent=err.message;}finally{save.disabled=cancel.disabled=false;}
  };
  window.addEventListener('hashchange',leave,{once:true});document.body.append(dialog);dialog.showModal();select.focus();
}
