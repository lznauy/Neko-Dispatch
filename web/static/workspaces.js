// Directory paths belong to the daemon. A task or source stores the registered ID.
function workspaceField({source = false} = {}) {
  const placeholder = source ? '' : `<option value="" disabled selected>${uiText("请选择工作区")}</option>`;
  return `<fieldset class="workspace-field"><legend>${uiText("工作区")}</legend>
    <select required id="workspace-choice" aria-label="${uiText("选择工作区")}" aria-describedby="workspace-hint" ${source ? 'data-source' : ''}>${placeholder}<option value="default">${uiText("默认工作区")}</option></select>
    <small id="workspace-hint" class="workspace-path" aria-live="polite"></small></fieldset>`;
}

function openWorkspaceDirectory(trigger, initial, choose) {
  const picker = document.createElement('dialog');
  picker.className = 'card-dialog directory-dialog';
  picker.setAttribute('aria-labelledby','directory-title');
  picker.innerHTML = `<h2 id="directory-title">${uiText("选择工作目录")}</h2>
    <form class="directory-address"><label for="directory-path">${uiText("当前目录")}</label>
      <div class="workspace-controls"><input id="directory-path" spellcheck="false" autocomplete="off">
      <button class="card-action" type="submit">${uiText("前往")}</button></div></form>
    <div class="directory-tools">
      <button class="card-action directory-home" type="button">${uiText("主目录")}</button>
      <button class="card-action directory-up" type="button" disabled>${uiText("上一级")}</button>
      <label><input type="checkbox">${uiText("显示隐藏目录")}</label>
    </div>
    <div class="directory-entries" aria-label="${uiText("子目录")}">
      <p role="status"></p><ul></ul>
    </div>
    <div class="dialog-actions"><button class="card-action directory-cancel" type="button">${uiText("取消")}</button>
      <button class="card-action primary directory-select" type="button" disabled>${uiText("使用此目录")}</button></div>`;
  document.body.append(picker);
  const path = $('#directory-path',picker), up = $('.directory-up',picker);
  const confirm = $('.directory-select',picker), hidden = $('input[type=checkbox]',picker);
  const list = $('ul',picker), status = $('[role=status]',picker);
  let current, generation = 0;
  function render() {
    list.replaceChildren();
    const children = current.directories.filter(d => hidden.checked || !d.name.startsWith('.'));
    status.textContent = children.length ? '' : uiText("没有可显示的子目录");
    for (const child of children) {
      const li = document.createElement('li'), button = document.createElement('button');
      button.type = 'button';
      button.textContent = child.name;
      button.onclick = () => navigate(child.path);
      li.append(button);
      list.append(li);
    }
    $('.directory-entries',picker).scrollTop = 0;
  }
  async function navigate(target) {
    const request = ++generation;
    if (list.contains(document.activeElement)) path.focus();
    current = null;
    up.disabled = confirm.disabled = true;
    list.replaceChildren();
    path.value = target || '~';
    status.textContent = uiText("正在读取目录…");
    const typed = path.value;
    try {
      const data = await api('/api/workspaces/directories?path='+encodeURIComponent(typed));
      if (request !== generation || !picker.open) return;
      current = data;
      if (path.value === typed) path.value = current.path;
      up.disabled = !current.parent;
      confirm.disabled = path.value !== current.path;
      render();
    } catch {
      if (request === generation && picker.open) status.textContent = uiText("无法读取这个目录。可以修改路径，或返回主目录。");
    }
  }
  $('form',picker).onsubmit = ev => { ev.preventDefault(); navigate(path.value); };
  path.oninput = () => { confirm.disabled = !current || path.value !== current.path; };
  hidden.onchange = () => { if (current) render(); };
  $('.directory-home',picker).onclick = () => navigate('~');
  up.onclick = () => { if (current?.parent) navigate(current.parent); };
  confirm.onclick = () => { if (current && current.path === path.value) { choose(current); picker.close(); } };
  const close = () => picker.close();
  $('.directory-cancel',picker).onclick = close;
  window.addEventListener('hashchange',close,{once:true});
  picker.onclose = () => {
    window.removeEventListener('hashchange',close);
    picker.remove();
    if (trigger.closest('dialog')?.open) trigger.focus();
  };
  picker.showModal();
  navigate(initial);
}

function bindWorkspaceField(dialog, initial = '', onDirectoryChange = null) {
  const select = $('#workspace-choice',dialog), hint = $('#workspace-hint',dialog);
  const source = select.hasAttribute('data-source');
  const initialOptions = [...select.options];
  let previousWorkspace;
  const update = () => {
    if (previousWorkspace === select.value) return;
    previousWorkspace = select.value;
    onDirectoryChange?.(select.value ? {workspace: select.value === 'default' ? '' : select.value} : null);
  };
  if (initial) {
    if (source) {
      const loading = new Option(uiText("正在读取已绑定工作区…"),'',false,true);
      loading.disabled = true;
      select.add(loading);
    }
    else select.add(new Option(uiText("已绑定工作区"),initial,true,true));
  }
  select.onchange = () => { hint.textContent = ''; update(); };
  update();
  api('/api/workspaces'+(source ? '?include=source' : '?include=default')).then(data => {
    const previous = select.value;
    select.replaceChildren(...initialOptions);
    for (const w of data.workspaces) select.add(new Option(w.name,w.id));
    if (source && initial && !previous) {
      if (data.workspaces.some(w=>w.id===initial)) select.value = initial;
      else {
        const unavailable = new Option(uiText("请重新选择工作区"),'',true,true);
        unavailable.disabled = true;
        select.add(unavailable);
        hint.textContent = uiText("原工作区不可用于此规则，请重新选择。");
      }
    } else {
      if (!source && initial && !data.workspaces.some(w=>w.id===initial)) select.add(new Option(uiText("已绑定工作区（不可用）"),initial));
      select.value = previous;
    }
    update();
  }).catch(() => { hint.textContent=uiText("暂时无法读取已登记的工作区。"); });
  return () => {
    if (!select.value) throw new Error(uiText("请选择工作区。"));
    return select.value === 'default' ? '' : select.value;
  };
}

let workspaceRequest = 0;
async function renderWorkspaces(id = '') {
  const request = ++workspaceRequest, target = location.hash;
  const current = () => request === workspaceRequest && target === location.hash;
  let data;
  try { data = await api('/api/workspaces?include=management'); }
  catch (e) {
    if (current()) $('#app').innerHTML = pageError(uiText("工作区"),e);
    return;
  }
  if (!current()) return;
  const app = $('#app');
  const back = `<a class="backlink" href="#/workspaces">${uiText("← 工作区")}</a>`;
  const project = data.workspaces.find(w => w.id === id);
  if (id && !project) {
    app.innerHTML = pageHeading(uiText("工作区"),back) + catalogEmpty(uiText("找不到这个工作区"),uiText("请返回列表重新选择。"));
    return;
  }
  if (!project) {
    const add = data.writable ? `<button type="button" class="card-action catalog-create" id="new-workspace">${uiText("＋ 添加自定义工作区")}</button>` : '';
    const list = workspaces => '<ul class="panel project-list">'+workspaces.map(w => `<li><a class="project-row" href="#/workspaces/${encodeURIComponent(w.id)}">
      <span class="project-identity"><strong>${esc(w.name)}</strong><code>${esc(w.path)}</code></span>
      <span class="project-count">${(data.tasks[w.id] || []).length} ${uiText("个任务")}</span></a></li>`).join('')+'</ul>';
    const custom = data.workspaces.filter(w => w.origin !== 'default');
    const defaults = data.workspaces.filter(w => w.origin === 'default');
    const customSection = `<section class="workspace-category"><h2>${uiText("自定义工作区")} <span class="page-count">${custom.length}</span></h2>
      ${custom.length ? list(custom) : `<p class="workspace-empty">${uiText("暂无自定义工作区。")}</p>`}</section>`;
    const defaultSection = defaults.length ? `<details class="workspace-category workspace-defaults">
      <summary>${uiText("默认工作区")} <span class="page-count">${defaults.length}</span></summary>${list(defaults)}</details>` : '';
    app.innerHTML = pageHeading(uiText("工作区"),add,data.workspaces.length) + (data.workspaces.length ? customSection + defaultSection :
      catalogEmpty(uiText("还没有工作区"),data.writable ? uiText("添加项目目录后，就可以在这个工作区创建任务。") : uiText("已登记的项目及其任务会显示在这里。")));
    const button = $('#new-workspace',app);
    if (button) button.onclick = () => newWorkspaceDialog(button);
    return;
  }
  const tasks = data.tasks[project.id] || [];
  const actions = data.writable && project.origin!=='default' ? `<button type="button" class="card-action catalog-create" id="workspace-task">${uiText("＋ 新建任务")}</button>` : '';
  const rows = tasks.map(t => `<li><a class="project-row" href="#/session/${encodeURIComponent(t.key)}"><strong>${esc(t.title)}</strong></a></li>`).join('');
  app.innerHTML = pageHeading(project.name,back) + `<div class="project-location"><span>${uiText("项目目录")}</span><code>${esc(project.path)}</code></div>
    <section class="project-group" aria-labelledby="workspace-tasks-heading">
      <header class="section-heading">
        <h2 id="workspace-tasks-heading">${uiText("工作区任务")} <span class="page-count">${tasks.length}<span class="visually-hidden"> ${uiText("个任务")}</span></span></h2>
        ${actions ? '<div class="page-actions">'+actions+'</div>' : ''}
      </header>
      ${rows ? '<ul class="panel project-list">'+rows+'</ul>' : `<p class="panel workspace-empty">${uiText("此工作区暂无任务。")}</p>`}
    </section>`;
  if (actions) {
    const create = $('#workspace-task',app);
    create.onclick = () => createCard(create, project.id);
  }
}

// The directory picker stays a separate modal so cancelling it preserves the form.
function workspaceDialog(trigger, title, fields, confirm, save) {
  const dialog = document.createElement('dialog');
  dialog.className = 'card-dialog workspace-dialog';
  dialog.setAttribute('aria-labelledby','project-dialog-title');
  dialog.innerHTML = `<form><h2 id="project-dialog-title">${esc(title)}</h2>${fields}
    <p class="action-error" role="alert"></p><div class="dialog-actions">
    <button type="button" class="card-action">${uiText("取消")}</button><button type="submit" class="card-action primary">${esc(confirm)}</button></div></form>`;
  const form = $('form',dialog), submit = $('button[type=submit]',form), cancel = $('.dialog-actions button',form);
  const error = $('.action-error',form);
  let busy = false;
  const origin = location.hash;
  const close = () => dialog.close();
  cancel.onclick = close;
  dialog.oncancel = e => { if (busy) e.preventDefault(); };
  dialog.onclose = () => {
    window.removeEventListener('hashchange',close);
    dialog.remove();
    if (origin === location.hash && trigger.isConnected) trigger.focus();
  };
  form.onsubmit = async e => {
    e.preventDefault();
    if (busy || submit.disabled || !form.reportValidity()) return;
    busy = true;
    cancel.disabled = submit.disabled = true;
    const controls = $('fieldset',form);
    controls.disabled = true;
    error.textContent = '';
    try {
      const destination = await save(dialog);
      if (dialog.open && origin === location.hash) {
        close();
        if (destination) location.hash = destination;
        else await route();
      }
    } catch (e) {
      error.textContent = e.message;
    } finally {
      busy = controls.disabled = cancel.disabled = submit.disabled = false;
    }
  };
  window.addEventListener('hashchange',close,{once:true});
  document.body.append(dialog);
  dialog.showModal();
  return dialog;
}

function newWorkspaceDialog(trigger) {
  const fields = `<fieldset class="project-fields"><legend class="visually-hidden">${uiText("自定义工作区")}</legend>
    <div class="project-field">
      <label for="project-path">${uiText("项目目录")}</label>
      <div class="project-directory-control">
        <input id="project-path" required placeholder="${uiText("项目路径")}" spellcheck="false" autocomplete="off">
        <button type="button" class="workspace-browse" aria-haspopup="dialog">${uiText("选择目录")}</button>
      </div>
    </div>
    <div class="project-field">
      <label for="project-name">${uiText("工作区名称")} <span>${uiText("可选")}</span></label>
      <input id="project-name" maxlength="80" placeholder="${uiText("默认使用目录名")}" autocomplete="off">
    </div></fieldset>`;
  const dialog = workspaceDialog(trigger,uiText("添加自定义工作区"),fields,uiText("添加"),async () => {
    const w = await mutateCard('/api/workspaces','POST',{mode:'custom',path:path.value.trim(),name:name.value.trim()});
    return '#/workspaces/'+encodeURIComponent(w.id);
  });
  const path = $('#project-path',dialog), name = $('#project-name',dialog);
  const browse = $('.workspace-browse',dialog);
  const updateNameHint = () => {
    const leaf = path.value.trim().split(/[/\\]/).filter(Boolean).pop();
    name.placeholder = leaf && !['~','.','..'].includes(leaf) ? Array.from(leaf).slice(0,80).join('') : uiText("默认使用目录名");
  };
  path.oninput = updateNameHint;
  browse.onclick = () => openWorkspaceDirectory(browse,path.value.trim() || '~',dir => {
    path.value = dir.path;
    updateNameHint();
  });
  browse.focus();
}
