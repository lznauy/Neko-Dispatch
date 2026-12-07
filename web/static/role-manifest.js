// Edit the package file independently of Dispatch execution presets.
function manifestURL(pkg,workspace='') {
  return '/api/role-packages/'+pkg.split('/').map(encodeURIComponent).join('/')+'/manifest'+
    (workspace?'?workspace='+encodeURIComponent(workspace):'');
}

function editRoleManifest(trigger, pkg, workspace, saved) {
  const creating=!pkg;
  const dialog=document.createElement('dialog');
  dialog.className='card-dialog channel-dialog schedule-dialog role-editor manifest-editor';
  dialog.setAttribute('aria-labelledby','manifest-title');
  const field=(key,label,rows,placeholder='')=>`<div><label for="manifest-${key}">${label}</label>${rows?
    `<textarea id="manifest-${key}" name="${key}" rows="${rows}" placeholder="${placeholder}" ${key==='instructions'?'required':''}></textarea>`:
    `<input id="manifest-${key}" name="${key}" ${key==='max_steps'?'type="number" min="0" max="200" step="1"':''}>`}</div>`;
  dialog.innerHTML=`<form><header><h2 id="manifest-title">${creating?uiText("新建角色"):uiText("编辑角色")}</h2>${pkg?'<code>'+esc(pkg)+'</code>':''}</header>
    <div class="role-editor-body">${creating?'': `<p class="manifest-path" role="status">${uiText("正在读取 role.yaml…")}</p>`}
      <fieldset class="manifest-fields" disabled>
      ${creating?`<div><label for="manifest-id">${uiText("角色标识")}</label><input id="manifest-id" required maxlength="255" pattern="[A-Za-z0-9][A-Za-z0-9_\\-]*" placeholder="${uiText("例如 weekly-report")}" title="${uiText("使用英文字母、数字、下划线或连字符")}"></div>`:''}
      ${field('name',uiText("显示名称"),0)}${field('description',uiText("角色简介"),2)}${field('instructions',uiText("角色职责"),7)}
      <div class="role-field-pair">${field('model',uiText("角色模型"),0)}${field('max_steps',uiText("最大步数"),0)}</div>
      <details class="manifest-advanced"><summary>${uiText("工具、技能与高级规则")}</summary>
        <small>${uiText("各字段使用 YAML。留空移除该字段，空列表写作 []。")}</small>
        ${field('tools',uiText("工具列表 · tools"),3,'- builtin/read')}
        ${field('skills',uiText("技能依赖 · skills"),3)}${field('mcp',uiText("MCP 服务 · mcp"),3)}
        ${field('run_as',uiText("运行方式 · run_as"),3)}${field('a2a',uiText("公开技能 · a2a"),3)}
      </details></fieldset></div>
    <footer><p class="action-error" role="alert"></p><div class="dialog-actions">
      <button type="button" class="card-action">${uiText("取消")}</button><button type="submit" class="card-action primary" disabled>${creating?uiText("创建角色"):uiText("保存 role.yaml")}</button>
    </div></footer></form>`;
  const form=$('form',dialog), fields=$('.manifest-fields',dialog), submit=$('[type=submit]',dialog);
  const cancel=$('[type=button]',dialog), error=$('.action-error',dialog);
  let original=creating?{fields:{}}:null, busy=false;
  function changes(){
    const result={};
    for(const input of fields.querySelectorAll('[name]')){
      if(input.value!==(original.fields[input.name] || ''))result[input.name]=input.value;
    }
    return result;
  }
  function validate(){submit.disabled=busy || !original || !Object.keys(changes()).length;}
  const leave=()=>dialog.close();
  cancel.onclick=leave;
  dialog.oncancel=e=>{if(busy)e.preventDefault();};
  dialog.onclose=()=>{window.removeEventListener('hashchange',leave);dialog.remove();if(trigger.isConnected)trigger.focus();};
  form.oninput=validate;
  form.onsubmit=async e=>{
    e.preventDefault();
    if(submit.disabled || busy)return;
    const url=manifestURL(creating?'user/'+$('#manifest-id',dialog).value:pkg,workspace);
    const patch=changes();
    busy=true;fields.disabled=cancel.disabled=submit.disabled=true;error.textContent='';
    try{
      await mutateCard(url,creating?'POST':'PUT',{version:original.version,fields:patch});
      if(dialog.open){leave();await saved();}
    }catch(e){error.textContent=e.message;}
    finally{busy=false;fields.disabled=cancel.disabled=false;validate();}
  };
  window.addEventListener('hashchange',leave,{once:true});
  document.body.append(dialog);dialog.showModal();cancel.focus();
  if(creating){
    fields.disabled=false;
    $('#manifest-id',dialog).focus();
    return;
  }
  api(manifestURL(pkg,workspace)).then(doc=>{
    if(!dialog.open)return;
    original=doc;
    for(const input of fields.querySelectorAll('[name]'))input.value=doc.fields[input.name] || '';
    $('.manifest-path',dialog).textContent=doc.path;
    fields.disabled=false;
    if(document.activeElement===cancel)form.elements.namedItem('name').focus();
  }).catch(e=>{$('.manifest-path',dialog).textContent=uiText("读取 role.yaml 失败");error.textContent=e.message;});
}
