/* nekodispatch observability dashboard — vanilla JS, no build step. */
'use strict';

const state = { live: {}, liveAt: 0, sessions: [], route: '',
  detail: null, detailChat: '', detailFetching: false, detailTimer: null, detailRequestedAt: 0 };

/* ---------- helpers ---------- */
const $ = (sel, root = document) => root.querySelector(sel);
function h(strings, ...vals) {
  return strings.reduce((acc, s, i) => acc + s + (vals[i] == null ? '' : vals[i]), '');
}
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
function fmtTokens(n) {
  n = Number(n || 0);
  if (n >= 1e6) return (n / 1e6).toFixed(n >= 1e7 ? 0 : 1) + 'M';
  if (n >= 1e3) return (n / 1e3).toFixed(n >= 1e4 ? 0 : 1) + 'k';
  return String(n);
}
function fmtMs(ms) {
  ms = Number(ms || 0);
  if (ms < 1000) return ms + 'ms';
  if (ms < 60000) return (ms / 1000).toFixed(1) + 's';
  const m = Math.floor(ms / 60000), s = Math.round((ms % 60000) / 1000);
  return m + 'm' + String(s).padStart(2, '0') + 's';
}
function fmtDuration(ms) {
  const total = Math.max(0, Math.floor(ms / 1000));
  const hh = Math.floor(total / 3600), mm = Math.floor((total % 3600) / 60), ss = total % 60;
  return [hh, mm, ss].map((v) => String(v).padStart(2, '0')).join(':');
}
const ts = (iso) => { const d = new Date(iso); return isNaN(d) ? '—' : d.toLocaleTimeString(uiLocale, { hour12: false }); };
const dt = (iso) => { const d = new Date(iso); return isNaN(d) ? '—' : d.toLocaleString(uiLocale, { hour12: false, month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }); };
const pct = (v) => (Number(v || 0) * 100).toFixed(1) + '%';
async function api(path) {
  const res = await fetch(path, { headers: { Accept: 'application/json' } });
  if (res.status === 401) { location.assign('/login'); throw new Error(uiText("请重新登录")); }
  if (!res.ok) {
    const body=await res.text();
    let message=body || res.statusText;
    if(res.headers.get('Content-Type')?.includes('application/json')){
      try { message=JSON.parse(body).error || message; } catch {}
    }
    throw Object.assign(new Error(uiError(message)),{status:res.status});
  }
  const data = await res.json();
  if (path !== '/healthz') $('#updated').textContent = `${uiText("数据获取于")} ` + new Date().toLocaleTimeString(uiLocale, {hour12:false});
  return data;
}
// History changes less often than the SSE snapshots. Share cached responses
// and in-flight requests across repaints, including authoritative empty lists.
const historyCache = new Map();
const HISTORY_REFRESH_MS = 15000;
async function historyAPI(path) {
  let entry = historyCache.get(path);
  if (entry?.data && Date.now() - entry.at < HISTORY_REFRESH_MS) return entry.data;
  if (entry?.pending) return entry.pending;
  entry = entry || {};
  historyCache.set(path, entry);
  entry.pending = api(path).then((data) => {
    entry.data = data;
    entry.at = Date.now();
    return data;
  }).finally(() => { entry.pending = null; });
  return entry.pending;
}

// Avoid replacing unchanged fragments, preserving focus and text selection.
const paintedHTML = new WeakMap();
function paintHTML(el, html) {
  // Child slots may be painted separately; compare the source template rather
  // than serializing their changing DOM back into the parent.
  if (paintedHTML.get(el) === html) return false;
  el.innerHTML = html;
  paintedHTML.set(el, html);
  return true;
}

function liveSessions() {
  // Once SSE has spoken, an empty snapshot really means no live processes.
  return state.liveAt ? Object.values(state.live) : state.sessions.filter((row) => row.live).map((row) => row.live);
}
// Each rendered list owns its observer. Replacing the list on a data update
// disconnects it, while resizing or rewrapping tags repacks the existing nodes.
if (typeof customElements !== 'undefined' && typeof ResizeObserver !== 'undefined') {
  customElements.define('task-grid', class extends HTMLElement {
    connectedCallback() {
      this.observer = new ResizeObserver(() => this.pack());
      this.observer.observe(this);
      for (const card of this.children) this.observer.observe(card);
      this.pack();
    }
    disconnectedCallback() {
      this.observer.disconnect();
    }
    pack() {
      if (!this.clientWidth || !this.children.length) return;
      const style = getComputedStyle(this);
      const widths = style.gridTemplateColumns.split(' ').map(parseFloat);
      const gap = parseFloat(style.columnGap);
      const bottoms = Array(widths.length).fill(0);
      const offsets = [0];
      for (let i = 1; i < widths.length; i++) offsets.push(offsets[i-1] + widths[i-1] + gap);
      const cards = Array.from(this.children);
      const heights = cards.map(card => card.getBoundingClientRect().height);
      cards.forEach((card, index) => {
        const column = bottoms.indexOf(Math.min(...bottoms));
        card.style.setProperty('--card-left', offsets[column] + 'px');
        card.style.setProperty('--card-top', bottoms[column] + 'px');
        bottoms[column] += heights[index] + gap;
      });
      this.style.minHeight = (Math.max(...bottoms) - gap) + 'px';
      this.classList.add('packed');
    }
  });
}
function liveCards(sessions, limit = sessions.length) {
  return sessions.length ? `<task-grid class="cards">${sessions.slice().sort(sortSessions).slice(0, limit).map(sessionCard).join('')}</task-grid>`
    : `<div class="panel empty">${uiText("当前没有活跃子进程。")}</div>`;
}

function statePill(st) {
  const map = { running: ['run', uiText("运行")], waiting: ['start', uiText("等待")], idle: ['idle', uiText("空闲")], starting: ['start', uiText("启动")], dead: ['dead', uiText("已退出")] };
  const [cls, label] = map[st] || ['', st || uiText("未知")];
  return `<span class="pill ${cls}">${label}</span>`;
}
const toneColor = { muted: 'var(--muted)', blue: 'var(--blue)', orange: 'var(--orange)', yellow: 'var(--gold)', violet: 'var(--violet)', free: 'transparent' };

/* ---------- realtime ---------- */
let dashboardStream;
let streamChat;
function connectStream() {
  // Static captures (?shot) skip the SSE stream: a never-ending connection
  // keeps headless browsers from ever reporting the page as idle.
  if (location.search.includes('shot')) return;
  const [, tab, id] = (location.hash || '').split('/');
  const chat = tab === 'session' && id ? decodeURIComponent(id) : '';
  if (dashboardStream && streamChat === chat) return;
  dashboardStream?.close();
  streamChat = chat;
  const es = new EventSource('/api/stream' + (chat ? '?chat=' + encodeURIComponent(chat) : ''));
  dashboardStream = es;
  es.addEventListener('activity', ev => {
    if (dashboardStream !== es || state.detailChat !== chat) return;
    const snapshot = JSON.parse(ev.data);
    if (snapshot.chatId !== chat) return;
    state.live[chat] = snapshot;
    state.liveAt = Date.now();
    if (state.detail) paintDetail(true);
  });
  es.addEventListener('snapshot', (ev) => {
    if (dashboardStream !== es) return;
    try {
      const data = JSON.parse(ev.data);
      state.live = {};
      for (const s of data.sessions || []) state.live[s.chatId] = s;
      state.liveAt = Date.now();
      setConn(true, uiText("实时正常"));
      $('#conn').title = `${data.liveSessions ?? 0} ${uiText("会话 ·")} ${data.activeTurns ?? 0} ${uiText("运行中")}`;
      render(true);
    } catch (e) { /* ignore malformed frame */ }
  });
  es.onerror = () => setConn(false, uiText("实时重连中"));
  es.onopen = () => setConn(true, uiText("实时已连接"));
}
function setConn(ok, text) {
  const el = $('#conn');
  el.className = 'conn ' + (ok ? 'ok' : 'bad');
  $('#conn-text').textContent = text;
  el.title = text;
}
setInterval(() => {
  if (!state.liveAt) return;
  const age = Date.now() - state.liveAt;
  if (age > 3000) setConn(false, `${uiText("实时延迟")} ` + Math.round(age / 1000) + 's');
}, 1500);

/* ---------- router ---------- */
function route() {
  const hash = location.hash || '#/overview';
  const [, tab, id] = hash.split('/');
  if (!['sessions','session','executions','execution'].includes(tab)) state.taskListReturn = null;
  state.route = hash;
  document.querySelectorAll('.topbar [data-tab]').forEach((a) => {
    // A turn page belongs to the turns tab; a session page to the sessions tab.
    const selected = a.dataset.tab === tab
      || (['session','execution','executions'].includes(tab) && a.dataset.tab === 'sessions')
      || (['turn','failed-turns','pending-failures'].includes(tab) && a.dataset.tab === 'turns');
    a.classList.toggle('active', selected);
    if (!selected) {
      a.removeAttribute('aria-current');
      return;
    }
    if (a.hasAttribute('aria-current')) return;
    a.setAttribute('aria-current', 'page');
    const nav = a.parentElement;
    if (nav.scrollWidth > nav.clientWidth) {
      const tabRect = a.getBoundingClientRect(), navRect = nav.getBoundingClientRect();
      if (tabRect.left < navRect.left) nav.scrollLeft += tabRect.left - navRect.left;
      else if (tabRect.right > navRect.right) nav.scrollLeft += tabRect.right - navRect.right;
    }
  });
  if (state.detailChat && (tab !== 'session' || !id || decodeURIComponent(id) !== state.detailChat)) {
    const reader = chatThreads.get($('#app').dataset.chat);
    if (reader) {
      reader.history = new Map();
      reader.notice = '';
      reader.detail = null;
      reader.loading = null;
      reader.synced = null;
      reader.retryAt = 0;
    }
  }
  if (tab === 'session' && id) return renderDetail(decodeURIComponent(id));
  // Leaving the detail view stops its poller.
  stopDetailRefresh();
  state.detail = null;
  state.detailChat = '';
  if (tab === 'executions' && id) return renderExecutionHistory(decodeURIComponent(id), hash.split('/')[3], hash.split('/')[4]);
  if (tab === 'execution' && id && hash.split('/')[3]) return renderExecutionResult(decodeURIComponent(id), decodeURIComponent(hash.split('/')[3]),hash.split('/')[4],hash.split('/')[5]);
  if (tab === 'turn' && id) return renderTurn(decodeURIComponent(id));
  if (tab === 'sessions') return renderSessions();
  if (tab === 'channels' || tab === 'schedules') { location.replace(tab==='channels' ? '#/sources/connections' : '#/sources'); return; }
  if (tab === 'definitions') return renderDefinitions(id);
  if (tab === 'sources') return renderSources();
  if (tab === 'workspaces') return renderWorkspaces(id);
  if (tab === 'failed-turns' || tab === 'pending-failures') return renderTurnHistory({pending:tab === 'pending-failures',from:id,to:hash.split('/')[3]}, Number(hash.split('/')[4]) || 1);
  if (tab === 'turns' && id) return renderTurnHistory({chatId:decodeURIComponent(id)}, Number(hash.split('/')[3]) || 1);
  if (tab === 'turns') return renderTurns();
  if (tab === 'events') return renderEvents();
  return renderOverview();
}
window.addEventListener('hashchange', () => { connectStream(); route(); });
window.addEventListener('resize', () => $('#chat-log')?.onscroll?.());

function render(liveOnly) {
  if (!liveOnly) return route();
  // Keep the current page but refresh live-dependent fragments.
  const tab = (location.hash || '#/overview').split('/')[1];
  if (tab === 'session' && state.detail) return paintDetail(true);
  if (tab === 'sessions' || tab === 'overview' || !tab) return route();
}

// refreshDetail re-fetches the detail payload so newly persisted turns appear
// in the table without leaving the page.
//
// The trigger cannot be the live turn counter: `live.turns` counts turns in the
// current subprocess and restarts from zero on every resume, while the table
// shows every recorded turn. Comparing them would never fire. Instead the view
// polls on its own cadence while it is open — one small request every few
// seconds, skipped while a fetch is already in flight.
const DETAIL_REFRESH_MS = 3000;

async function refreshDetail() {
  const chatId = state.detailChat;
  if (!chatId || state.detailFetching) return;
  state.detailFetching = true;
  const settingsRevision = state.settingsRevision;
  const requestedAt = Date.now();
  try {
    const detail = await api('/api/sessions/' + encodeURIComponent(chatId) + '?results=latest&turns=' + turnPageSize());
    if (state.detailChat !== chatId || settingsRevision !== state.settingsRevision) return;
    if (state.detail?.card && detail.card?.id !== state.detail.card.id) {
      historyCache.clear(); location.hash = '#/sessions'; return;
    }
    if (redirectDeletedConversation(detail)) return;
    const replacesStream = state.liveAt && state.liveAt >= state.detailRequestedAt && requestedAt > state.liveAt;
    state.detailRequestedAt = requestedAt;
    // Only repaint when something actually changed, so typing and scrolling are
    // not disturbed every few seconds.
    if (!replacesStream && !detailChanged(detail)) {
      state.detail = detail;
      const thread = chatThreads.get(chatThreadKey(chatId, detail.card?.id));
      if (thread?.retryAt && Date.now() >= thread.retryAt) paintDetail(true);
      return;
    }
    state.detail = detail;
    paintDetail(true);
  } catch (e) {
    if (e.status === 404 && state.detailChat === chatId) {
      historyCache.clear(); location.hash = '#/sessions';
    }
  } finally {
    state.detailFetching = false;
  }
}

// detailChanged reports whether the freshly fetched payload differs enough from
// the rendered one to be worth a repaint.
function detailChanged(next) {
  const prev = state.detail;
  if (!prev) return true;
  if (next.card?.title !== prev.card?.title || next.card?.chatType !== prev.card?.chatType || JSON.stringify(displayTags(next.card)) !== JSON.stringify(displayTags(prev.card))) return true;
  if (next.workspacePath !== prev.workspacePath || next.card?.workspace?.id !== prev.card?.workspace?.id ||
      next.chatEnabled !== prev.chatEnabled) return true;
  if (next.roleSelectionEnabled !== prev.roleSelectionEnabled) return true;
  if (next.modelPreference !== prev.modelPreference || next.reasoningEffortPreference !== prev.reasoningEffortPreference ||
      next.modelSelectionEnabled !== prev.modelSelectionEnabled || next.roleModel !== prev.roleModel) return true;
  if (next.cardWriteHint !== prev.cardWriteHint || next.cardManagement !== prev.cardManagement) return true;
  if (next.externalEnabled !== prev.externalEnabled || JSON.stringify(next.executions) !== JSON.stringify(prev.executions)) return true;
  if (JSON.stringify(next.conversationCompletions) !== JSON.stringify(prev.conversationCompletions)) return true;
  if (JSON.stringify(next.conversations) !== JSON.stringify(prev.conversations) || next.card?.id !== prev.card?.id || next.card?.deleting !== prev.card?.deleting || next.sessionId !== prev.sessionId || next.snapshotState !== prev.snapshotState ||
      next.live?.sessionId !== prev.live?.sessionId || next.live?.state !== prev.live?.state ||
      next.live?.model !== prev.live?.model || next.live?.reasoningEffort !== prev.live?.reasoningEffort ||
      next.live?.snapshotState !== prev.live?.snapshotState) return true;
  if (JSON.stringify(next.live?.current) !== JSON.stringify(prev.live?.current) || next.live?.last?.id !== prev.live?.last?.id) return true;
  if ((next.turnTotal ?? 0) !== (prev.turnTotal ?? 0)) return true;
  const a = next.turnsList?.[0];
  const b = prev.turnsList?.[0];
  if (!a || !b) return false;
  return a.id !== b.id || a.finishedAt !== b.finishedAt;
}

// startDetailRefresh keeps one timer alive for the detail view; leaving the
// page or switching chats cancels it.
function startDetailRefresh() {
  stopDetailRefresh();
  state.detailTimer = setInterval(refreshDetail, DETAIL_REFRESH_MS);
}

function stopDetailRefresh() {
  if (state.detailTimer) {
    clearInterval(state.detailTimer);
    state.detailTimer = null;
  }
}

// turnPageSize is how many recent turns the detail view keeps loaded.
function turnPageSize() {
  return 50;
}

function catalogEmpty(title, detail) {
  return '<section class="panel catalog-empty"><strong>'+esc(title)+'</strong><p>'+esc(detail)+'</p></section>';
}

function pageHeading(title, actions = '', count = null) {
  const total = count == null ? '' : `<span class="page-count mono">${esc(count)}</span>`;
  return `<header class="page-heading"><div class="page-title"><h1>${esc(title)}</h1>${total}</div>${actions}</header>`;
}

function pageError(title, error, actions = '') {
  return pageHeading(title, actions) + `<div class="panel empty">${uiText("加载失败：")}${esc(error.message)}</div>`;
}

/* ---------- sessions ---------- */
function sortSessions(a, b) {
  const rank = { running: 0, waiting: 1, starting: 2, idle: 3, dead: 4 };
  const ra = rank[a.state] ?? 9, rb = rank[b.state] ?? 9;
  if (ra !== rb) return ra - rb;
  return new Date(b.lastActivityAt || b.lastSeen || 0) - new Date(a.lastActivityAt || a.lastSeen || 0);
}

function sortOfflineTasks(a, b) {
  const time = row => Math.max(0, Date.parse(row.lastSeen) || 0);
  return time(b) - time(a) || Number(!!b.sessionId) - Number(!!a.sessionId) ||
    (a.card?.title || a.chatId).localeCompare(b.card?.title || b.chatId, uiLocale) ||
    a.chatId.localeCompare(b.chatId);
}

function sourceLabel(card) {
  if (card?.origin === 'schedule') return uiText("定时计划");
  if (card?.origin === 'a2a') return 'A2A · '+card.instance.replace(/^\$a2a\//,'');
  if (card?.origin === 'webhook') return 'Webhook · '+card.instance;
  if (card?.source === 'external') return `${uiText("外部工单 ·")} ` + card.instance;
  if (card?.source === 'wecom' && card.botId) return `${uiText("企业微信 ·")} ` + card.botId;
  return ({wecom:uiText("企业微信机器人"), dashboard:uiText("管理后台")})[card?.source] || card?.source || '';
}
function wecomTag(card) {
  if (card?.source !== 'wecom') return '';
  return ({group:uiText("企微群聊"), single:uiText("企微私聊")})[card.chatType] || uiText("企业微信");
}

function displayTags(card, {forFilter = false} = {}) {
  const source = Object.entries(card?.sourceTags || {})
    .filter(([key, value]) => forFilter || value !== card.title || !['wecomGroupName', 'wecomSenderName'].includes(key))
    .map(([, value]) => value);
  return [...new Set([...source, ...(card?.tags || [])])];
}

function tagChips(tags, card) {
  return tags.map(tag => {
    let label = tag;
    if (tag === card?.sourceTags?.wecomSenderId) label = `${uiText("发起人 ID ·")} ` + tag;
    else if (tag === card?.sourceTags?.wecomSenderName) label = `${uiText("发起人 ·")} ` + tag;
    return `<span class="task-tag" title="${esc(label)}">${esc(label)}</span>`;
  }).join('');
}

function cardBadge(card) {
  if (!card) return '';
  const source = wecomTag(card) || sourceLabel(card);
  return `<div class="detail-tags"><span class="pill detail-source" title="${esc(sourceLabel(card))}">${esc(source)}</span>${tagChips(displayTags(card), card)}</div>`;
}
function rememberCards(data) {
  state.sessions = data.sessions || [];
  state.threadOwners = data.threadOwners || {};
  state.cardManagement = !!data.cardManagement;
}
function knownCard(key) { return state.sessions.find(row => row.chatId === (state.threadOwners?.[key] || key))?.card; }
function chatThreadKey(key, cardId) { return cardId ? cardId + '/' + key : key; }

async function taskRoleChoices(scope) {
  const query=new URLSearchParams({scope:'task',...scope});
  const [definitions,catalog]=await Promise.all([
    api('/api/definitions').catch(()=>null),
    api('/api/role-packages?'+query).catch(err=>({roles:[],error:err.message || uiText("角色包目录暂不可用。"),workspaceUnavailable:err.status===400}))
  ]);
  const packages=new Map((catalog?.roles || []).filter(pkg=>pkg.main).map(pkg=>[pkg.id,pkg]));
  const roles=[];
  const bound=new Set();
  for(const role of definitions?.roles || []){
    if(role.id==='default' || (role.package && !packages.has(role.package)))continue;
    roles.push({...role,source:packages.get(role.package)?.source});
    bound.add(role.package);
  }
  for(const pkg of packages.values()){
    if(!bound.has(pkg.id))roles.push({id:pkg.id,name:pkg.id.split('/').pop(),source:pkg.source,instruction:pkg.description});
  }
  const issues=catalog.error ? [catalog.error] : catalogIssues(catalog);
  if(!definitions)issues.push(uiText("已保存角色暂不可用。"));
  return {roles,notice:issues.join(' '),workspaceUnavailable:!!catalog.workspaceUnavailable};
}

function fillRoleOptions(select,roles,defaultValue='') {
  const groups = {
    builtin: {label:uiText("系统角色"), options:[]},
    project: {label:uiText("当前工作区"), options:[]},
    user: {label:uiText("全局角色"), options:[]},
    custom: {label:uiText("自定义角色"), options:[]}
  };
  for(const role of roles){
    const option=new Option(role.name,role.id);
    if(role.source==='project')option.dataset.project='true';
    (groups[role.source] || groups.custom).options.push(option);
  }
  const fragment = document.createDocumentFragment();
  for (const group of Object.values(groups)) {
    const options = group.options.sort((a,b) => a.text.localeCompare(b.text,uiLocale));
    if (group === groups.builtin) options.unshift(new Option(uiText("默认 Agent"),defaultValue));
    if (!options.length) continue;
    const section = document.createElement('optgroup');
    section.label = group.label;
    section.append(...options);
    fragment.append(section);
  }
  select.replaceChildren(fragment);
}

function bindChatRoleField(dialog, taskKey) {
  const select=$('#chat-role-choice',dialog), status=$('#chat-role-status',dialog);
  let generation=0;
  let previousGlobal='';
  return async (scope={})=>{
    const request=++generation;
    if(!select.disabled)previousGlobal=select.selectedOptions[0]?.dataset.project ? '' : select.value;
    select.disabled=true;
    select.replaceChildren(new Option(scope?uiText("正在读取角色…"):uiText("请先选择工作区"),''));
    status.textContent='';
    if(!scope)return;
    const {roles,notice,workspaceUnavailable}=await taskRoleChoices(taskKey?{task:taskKey}:scope);
    if(request!==generation || !dialog.open)return;
    if(workspaceUnavailable){
      select.replaceChildren(new Option(uiText("工作区不可用"),''));
      const hint=$('#workspace-hint',dialog) || status;
      hint.textContent=notice;
      return;
    }
    fillRoleOptions(select,roles);
    select.value=roles.some(role=>role.id===previousGlobal && role.source!=='project')?previousGlobal:'';
    select.disabled=false;
    status.textContent=notice;
  };
}

function showCardDialog({title, label, initial, tags, automaticTags = [], selectWorkspace = false, initialWorkspace = '', selectRole = false, taskKey = '', description, items, confirm, pending, submit}, trigger) {
  const dialog = document.createElement('dialog');
  dialog.className = 'card-dialog';
  dialog.setAttribute('aria-labelledby', 'card-dialog-title');
  if (description) dialog.setAttribute('aria-describedby', 'card-dialog-description');
  dialog.innerHTML = `<form>
    <h2 id="card-dialog-title">${esc(title)}</h2>
    ${label ? `<label for="card-dialog-name">${esc(label)}</label><input id="card-dialog-name" autocomplete="off" required>` : ''}
    ${selectWorkspace ? workspaceField() : ''}
    ${selectRole ? `<fieldset class="workspace-field"><legend>${uiText("对话角色")}</legend><select id="chat-role-choice" aria-label="${uiText("对话角色")}" aria-describedby="chat-role-status"><option value="">${uiText("默认 Agent")}</option></select><small class="workspace-path" id="chat-role-status" role="status"></small></fieldset>` : ''}
    ${automaticTags.length ? `<fieldset class="auto-tag-group"><legend>${uiText("自动标签（只读）")}</legend><div class="card-tags">${tagChips(automaticTags)}</div></fieldset>` : ''}
    ${tags ? `<label for="card-tag-input">${automaticTags.length ? uiText("手动标签") : uiText("标签")}</label><div class="tag-editor">
      <ul class="tag-list" aria-label="${uiText("已添加的标签")}"></ul>
      <div class="tag-entry"><input id="card-tag-input" autocomplete="off" placeholder="${uiText("输入标签，按回车添加")}"><button type="button" class="add-tag">${uiText("添加")}</button></div>
      <span class="visually-hidden tag-feedback" role="status"></span></div>` : ''}
    ${description ? `<p id="card-dialog-description">${esc(description)}</p>` : ''}
    ${items ? `<ul class="cleanup-turns">${items.map(item => '<li>' + esc(item) + '</li>').join('')}</ul>` : ''}
    <p class="action-error" role="alert"></p>
    <div class="dialog-actions"><button type="button" class="card-action">${uiText("取消")}</button>
      <button type="submit" class="card-action ${label ? 'primary' : 'destructive'}">${esc(confirm)}</button></div>
  </form>`;
  const input = $('input', dialog);
  const tagInput = $('#card-tag-input', dialog);
  const selectedTags = [...(tags || [])];
  const loadRoles=selectRole?bindChatRoleField(dialog,taskKey):null;
  let workspace=null;
  const cancel = $('.dialog-actions button', dialog);
  const action = $('button[type="submit"]', dialog);
  const error = $('.action-error', dialog);
  const origin = location.hash;
  let busy = false;
  const leave = () => dialog.close();
  window.addEventListener('hashchange', leave, {once:true});
  dialog.onclose = () => {
    window.removeEventListener('hashchange', leave);
    dialog.remove();
    if (location.hash !== origin) return;
    if (trigger?.isConnected) { trigger.focus(); return; }
    const replacement = trigger?.id ? document.getElementById(trigger.id) :
      [...document.querySelectorAll('[data-card-id]')].find(b => b.dataset.cardId === trigger?.dataset.cardId && b.className === trigger?.className);
    (replacement || $('#new-card'))?.focus();
  };
  cancel.onclick = leave;
  dialog.oncancel = ev => { if (busy) ev.preventDefault(); };
  const validate = () => {
    const name = input?.value.trim() || '';
    const tooLong = name !== initial && [...name].length > 80;
    const draft = tagInput?.value.trim() || '';
    const tagError = [...draft].length > 80 ? uiText("标签最多 80 个字符。") :
      draft && selectedTags.length >= 12 && !selectedTags.includes(draft) ? uiText("最多可添加 12 个标签。") : '';
    error.textContent = tagError || (tooLong ? uiText("名称最多可输入 80 个字符。") : '');
    action.disabled = busy || (selectRole && $('#chat-role-choice',dialog).disabled) || !!input && (!name || tooLong || !!tagError);
    if (tagInput) $('.add-tag', dialog).disabled = busy || !draft || !!tagError;
  };
  if (input) {
    input.value = initial || '';
    input.oninput = validate;
  }
  if (tagInput) {
    const list = $('.tag-list', dialog);
    const feedback = $('.tag-feedback', dialog);
    const paintTags = () => {
      list.innerHTML = selectedTags.map((tag, index) =>
        `<li class="edit-tag"><span>${esc(tag)}</span><button type="button" class="tag-remove" data-index="${index}" aria-label="${esc(`${uiText("移除标签")} ` + tag)}">×</button></li>`).join('');
      validate();
    };
    list.onclick = event => {
      const button = event.target.closest('.tag-remove');
      if (busy || !button) return;
      const [removed] = selectedTags.splice(Number(button.dataset.index), 1);
      feedback.textContent = `${uiText("已移除标签")} ` + removed;
      paintTags();
      tagInput.focus();
    };
    const add = $('.add-tag', dialog);
    add.onclick = () => {
      const value = tagInput.value.trim();
      if (add.disabled || !value) return;
      if (selectedTags.includes(value)) {
        feedback.textContent = `${uiText("标签已存在")} ` + value;
      } else {
        selectedTags.push(value);
        feedback.textContent = `${uiText("已添加标签")} ` + value;
      }
      tagInput.value = '';
      paintTags();
      tagInput.focus();
    };
    tagInput.oninput = validate;
    tagInput.onkeydown = event => {
      if (event.key !== 'Enter' || event.isComposing || event.keyCode === 229) return;
      event.preventDefault();
      add.click();
    };
    paintTags();
  }
  $('form', dialog).onsubmit = async ev => {
    ev.preventDefault();
    if (busy || action.disabled || (workspace && !dialog.querySelector("form").reportValidity())) return;
    busy = true;
    action.disabled = cancel.disabled = true;
    if (input) input.readOnly = true;
    if (tagInput) tagInput.readOnly = true;
    action.textContent = pending;
    error.textContent = '';
    try {
      const draft = tagInput?.value.trim();
      const values = draft && !selectedTags.includes(draft) ? [...selectedTags, draft] : selectedTags;
      const roleId=selectRole?$('#chat-role-choice',dialog).value:undefined;
      const destination = await submit(input?.value.trim(), values, workspace ? await workspace() : undefined,roleId);
      if (dialog.open && location.hash === origin) {
        dialog.close();
        if (destination && destination !== location.hash) location.hash = destination;
        else await route();
      }
    } catch (e) {
      if (dialog.open) error.textContent = e.message;
    } finally {
      busy = false;
      if (input) input.readOnly = false;
      if (tagInput) tagInput.readOnly = false;
      action.disabled = cancel.disabled = false;
      action.textContent = confirm;
    }
  };
  document.body.append(dialog);
  dialog.showModal();
  const reloadRoles=async scope=>{
    const loading=loadRoles(scope);
    validate();
    await loading;
    validate();
  };
  if(selectWorkspace)workspace=bindWorkspaceField(dialog,initialWorkspace,selectRole?reloadRoles:null);
  else if(selectRole)reloadRoles();
  validate();
  (input || cancel).focus();
  if (initial) input.select();
  return dialog;
}

function newConversation(card, trigger) {
  showCardDialog({title:uiText("新建对话"), label:uiText("对话名称"), selectRole:true,taskKey:card.key, confirm:uiText("新建对话"), pending:uiText("创建中…"),
    submit: async (title,tags,workspaceId,roleId) => {
      const conv = await mutateCard('/api/sessions/' + encodeURIComponent(card.key) + '/conversations', 'POST', {cardId:card.id, title,roleId});
      return '#/session/' + encodeURIComponent(conv.key);
    }}, trigger);
}

async function mutateCard(path, method, input) {
  const response = await fetch(path, {method, headers:{'Content-Type':'application/json'}, body:JSON.stringify(input)});
  if (response.status === 401) { location.assign('/login'); throw new Error(uiText("请重新登录")); }
  if (!response.ok) {
    const error = await response.json();
    const failure=new Error(uiError(error.error) || uiText("操作失败"));
    failure.status=response.status;
    throw failure;
  }
  historyCache.clear();
  if (response.status !== 204) return response.json();
}

function createCard(trigger, initialWorkspace = '') {
  showCardDialog({title:uiText("新建任务"), label:uiText("任务名称"), tags:[], selectWorkspace:true,selectRole:true, initialWorkspace, confirm:uiText("新建任务"), pending:uiText("创建中…"),
    submit: async (title, tags, workspaceId,roleId) => {
      const card = await mutateCard('/api/sessions', 'POST', {title, tags, workspaceId,roleId});
      return '#/session/' + encodeURIComponent(card.key);
    }}, trigger);
}

function renameCard(card, trigger) {
  const tags = card.tags || [];
  const labels = {wecomSenderId:uiText("发起人 ID"), wecomSenderName:uiText("发起人"), wecomChatId:uiText("群 ID"), wecomGroupName:uiText("群名")};
  const automaticTags = [wecomTag(card), ...Object.entries(card.sourceTags || {}).map(([key, value]) =>
    labels[key] ? labels[key] + ' · ' + value : value)].filter(Boolean);
  showCardDialog({title:uiText("编辑任务"), label:uiText("任务名称"), initial:card.title, tags, automaticTags,
    description:card.source === 'wecom' && card.chatType === 'group'
      ? uiText("默认使用企微群名，手动改名后会保留自定义名称。群 ID 会自动显示为标签。") : '',
    confirm:uiText("保存"), pending:uiText("保存中…"),
    submit: (title, values) => {
      const tagsChanged = JSON.stringify(values) !== JSON.stringify(tags);
      if (title === card.title && !tagsChanged) return;
      return mutateCard('/api/sessions/' + encodeURIComponent(card.key), 'PATCH',
        {cardId:card.id, title:title === card.title ? undefined : title, tags:tagsChanged ? values : undefined});
    }
  }, trigger);
}

function renameButton(card, enabled, detail = false) {
  return `<button type="button" class="card-action rename-action" ${detail ? 'id="rename-card"' : ''} ${enabled && !card.deleting ? '' : 'disabled'}
    data-rename-key="${esc(card.key)}" data-card-id="${esc(card.id)}" aria-label="${esc(uiText("编辑任务：") + card.title)}" title="${uiText("编辑任务")}">
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m15 5 4 4M4 20l4-1L20 7a2.8 2.8 0 0 0-4-4L4 15z"/></svg>${detail ? uiText("编辑任务") : ''}
  </button>`;
}

function deleteCard(card, chatId, sessionId, trigger) {
  const confirm = card.deleting ? uiText("重试删除") : uiText("删除任务");
  const consequence = card.source === 'wecom' ? uiText("该聊天下次发言时会创建新任务。") : '';
  showCardDialog({title:confirm, description:`${uiText("删除「")}${card.title || chatId}${uiText("」将一并删除任务内所有对话、会话快照、录制和轮次历史。此操作无法撤销。")}${consequence}`,
    confirm, pending:uiText("删除中…"), submit: async () => {
      try {
        await mutateCard('/api/sessions/' + encodeURIComponent(chatId), 'DELETE', {cardId:card.id, sessionId});
      } catch (e) {
        historyCache.delete('/api/sessions');
        if (state.detailChat === chatId) await refreshDetail();
        else if (location.hash === '#/sessions') await renderSessions();
        throw e;
      }
      for (const key of chatThreads.keys()) if (key.startsWith(card.id + '/')) chatThreads.delete(key);
      return state.detail?.card?.id === card.id ? '#/sessions' : '';
    }}, trigger);
}

function deleteButton(card, chatId, enabled, detail = false) {
  const label = card.deleting ? uiText("重试删除") : uiText("删除任务");
  return `<button type="button" class="card-action delete-action" ${detail ? 'id="delete-card"' : ''} ${enabled ? '' : 'disabled'}
    data-delete-key="${esc(chatId)}" data-card-id="${esc(card.id)}" aria-label="${esc(label + '：' + (card.title || chatId))}" title="${label}">
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13M10 10v7m4-7v7"/></svg>${detail ? label : ''}
  </button>`;
}

function manageableCard(link, card, chatId) {
  if (!card) return link;
  return `<div class="card-item">${link}${renameButton(card, state.cardManagement)}${deleteButton(card, chatId, state.cardManagement)}</div>`;
}

function bindCardActions(root) {
  for (const button of root.querySelectorAll('[data-rename-key]:enabled')) {
    button.onclick = () => {
      const card = knownCard(button.dataset.renameKey);
      if (card?.id === button.dataset.cardId) renameCard(card, button);
    };
  }
  for (const button of root.querySelectorAll('[data-delete-key]:enabled')) {
    button.onclick = () => {
      const key = button.dataset.deleteKey;
      const card = knownCard(key);
      if (card?.id !== button.dataset.cardId) return;
      const row = state.sessions.find(item => item.chatId === key);
      const live = state.liveAt ? state.live[key] : row?.live;
      deleteCard(card, key, live?.sessionId || row?.sessionId || '', button);
    };
  }
}

function cardSummary({row, card, status, snapshot, when, failed}) {
  const title = card?.title || row.chatId;
  const tag = wecomTag(card);
  const tags = displayTags(card);
  const source = tag ? '' : sourceLabel(card);
  const model = row.model;
  return manageableCard(`<a class="card" href="#/session/${encodeURIComponent(row.chatId)}">
    <div class="card-heading"><strong class="card-name" title="${esc(title)}">${esc(title)}</strong></div>
    <div class="card-meta">
      ${tag ? `<span class="wecom-tag" title="${esc(sourceLabel(card))}">${esc(tag)}</span>` : ''}
      ${source ? `<span class="card-source" title="${esc(source)}">${esc(source)}</span>` : ''}
      ${model ? `<span class="card-model" title="${esc(uiText("模型：") + model)}">${esc(model)}</span>` : ''}
    </div>
    ${tags.length ? `<div class="card-tags">${tagChips(tags, card)}</div>` : ''}
    <div class="card-activity">
      <span class="card-state" ${snapshot ? `title="${esc(snapshot)}"` : ''}>${status}${snapshot ? `<span class="visually-hidden">，${esc(snapshot)}</span>` : ''}</span>
      <span>${uiText("{count} 轮",{count:row.turns ?? 0})}</span>
      ${failed > 0 ? `<span class="card-failure">${failed} ${uiText("次失败")}</span>` : ''}
      ${Date.parse(when) > 0 ? `<time datetime="${esc(when)}" title="${uiText("最近活动")}">${dt(when)}</time>` : ''}
    </div>
  </a>`, card, row.chatId);
}

function sessionCard(s) {
  return cardSummary({
    row:s, card:knownCard(s.chatId), status:statePill(s.state), snapshot:snapshotLabel(s.snapshotState, true),
    when:s.lastActivityAt, failed:s.failedTurns,
  });
}

async function renderSessions() {
  const app = $('#app');
  const target = location.hash;
  let data;
  try { data = await historyAPI('/api/sessions'); }
  catch (e) {
    if (location.hash === target) app.innerHTML = pageError(uiText("任务"), e);
    return;
  }
  if (location.hash !== target) return;
  rememberCards(data);
  paintSessions(data);
}

function taskGroupHeading(title, count) {
  return `<h2 class="task-group-heading"><span class="task-group-label">${title}<span class="task-group-count">${count}<span class="visually-hidden"> ${uiText("个任务")}</span></span></span></h2>`;
}

function paintSessions(data) {
  const app = $('#app');
  const query = (state.taskNameFilter || '').trim().toLowerCase();
  const selectedTag = state.taskTagFilter;
  const filtered = !!(query || selectedTag || state.sourceFilter);
  const cardsByKey = new Map();
  for (const row of state.sessions) {
    if (row.card) cardsByKey.set(state.threadOwners[row.chatId] || row.chatId, row.card);
  }
  // Each card opens its most active conversation. Other conversations remain selectable in detail.
  const seen = new Set();
  const firstForCard = row => {
    const key = state.threadOwners[row.chatId] || row.chatId;
    const card = cardsByKey.get(key);
    if (seen.has(key)) return false;
    seen.add(key);
    if (state.sourceFilter && (card?.origin || card?.source) !== state.sourceFilter) return false;
    if (query && !(card?.title || row.chatId).toLowerCase().includes(query)) return false;
    if (selectedTag && selectedTag !== wecomTag(card) && !displayTags(card, {forFilter:true}).includes(selectedTag)) return false;
    return true;
  };
  const live = liveSessions().sort(sortSessions).filter(firstForCard);
  const offline = state.sessions.filter(row => row.card?.deleting || (row.card && row.card.source !== 'wecom') ||
    row.turns !== 0 || row.snapshotState !== 'missing').sort(sortOfflineTasks).filter(firstForCard);
  const enteringList = !$('#sessions-live', app);
  if (enteringList) {
    app.innerHTML = `<section class="sessions-view" id="sessions-view" aria-label="${uiText("任务")}"><header id="sessions-heading" class="page-heading"></header>
      <div class="task-filters" role="search" aria-label="${uiText("筛选任务")}">
        <label class="task-search"><svg viewBox="0 0 20 20" aria-hidden="true"><circle cx="8.5" cy="8.5" r="5.5"/><path d="m13 13 4 4"/></svg><input type="search" id="task-name-filter" aria-label="${uiText("搜索任务名")}" placeholder="${uiText("搜索任务名")}" autocomplete="off"></label>
        <label class="task-select"><span aria-hidden="true">${uiText("标签")}</span><select id="task-tag-filter" aria-label="${uiText("按标签筛选")}"></select></label>
        <label class="task-select"><span aria-hidden="true">${uiText("来源")}</span><select id="source-filter" aria-label="${uiText("任务来源")}"></select></label>
        <button type="button" class="card-action" id="clear-task-filters">${uiText("清除筛选")}</button>
      </div><div id="sessions-live"></div><div id="sessions-history"></div></section>`;
    $('#sessions-view', app).onclick = event => {
      const link = event.target.closest('a.card');
      if (link && !event.ctrlKey && !event.metaKey && !event.shiftKey && !event.altKey) {
        state.taskListReturn = {hash:link.hash, top:link.getBoundingClientRect().top};
      }
    };
  }
  const sourceNames = {a2a:'A2A',wecom:uiText("企业微信机器人"),dashboard:uiText("管理后台"),external:uiText("外部工单"),webhook:'Webhook',schedule:uiText("定时计划")};
  const sources = new Set(state.sessions.map(row => row.card?.origin || row.card?.source).filter(Boolean));
  if (state.sourceFilter) sources.add(state.sourceFilter);
  const sourceOptions = [...sources].sort().map(s => `<option value="${esc(s)}">${esc(sourceNames[s] || s)}</option>`).join('');
  const tags = new Set();
  for (const card of cardsByKey.values()) {
    for (const tag of displayTags(card, {forFilter:true})) tags.add(tag);
    const autoTag = wecomTag(card);
    if (autoTag) tags.add(autoTag);
  }
  if (selectedTag) tags.add(selectedTag);
  const tagOptions = [...tags].sort((a,b) => a.localeCompare(b, uiLocale)).map(t =>
    `<option value="${esc(t)}">${esc(t)}</option>`).join('');
  paintHTML($('#sessions-heading', app), `<div class="page-title"><h1>${uiText("任务")}</h1><span class="task-tally mono" role="status"><span id="sessions-count"></span><span id="sessions-total"></span></span><span id="sessions-presence"></span></div>
    <div class="page-actions"><button class="card-action" id="new-card" ${data.cardManagement ? '' : 'disabled'}><span aria-hidden="true">＋</span> ${uiText("新建任务")}</button></div>
    ${data.cardWriteHint ? `<p class="card-write-hint">${esc(uiText(data.cardWriteHint))}</p>` : ''}`);
  const matches = live.length + offline.length;
  $('#sessions-count', app).textContent = matches;
  $('#sessions-total', app).textContent = filtered ? ' / ' + seen.size : '';
  const presence = $('#sessions-presence', app);
  presence.textContent = `${uiText("实时")} ` + live.length;
  presence.className = live.length ? 'is-live' : '';
  const source = $('#source-filter', app);
  paintHTML(source, `<option value="">${uiText("全部")}</option>` + sourceOptions);
  source.value = state.sourceFilter || '';
  source.dataset.active = String(!!source.value);
  source.onchange = () => { state.sourceFilter = source.value; paintSessions(data); };
  const tag = $('#task-tag-filter', app);
  paintHTML(tag, `<option value="">${uiText("全部")}</option>` + tagOptions);
  tag.value = selectedTag || '';
  tag.dataset.active = String(!!tag.value);
  tag.onchange = () => { state.taskTagFilter = tag.value; paintSessions(data); };
  const name = $('#task-name-filter', app);
  if (name.value !== (state.taskNameFilter || '')) name.value = state.taskNameFilter || '';
  name.oninput = () => { state.taskNameFilter = name.value; paintSessions(data); };
  const clear = $('#clear-task-filters', app);
  clear.disabled = !(filtered || name.value);
  clear.onclick = () => {
    state.taskNameFilter = state.taskTagFilter = state.sourceFilter = '';
    paintSessions(data);
    name.focus();
  };
  const create = $('#new-card', app);
  if (data.cardManagement && create) create.onclick = () => createCard(create);
  paintHTML($('#sessions-live', app), live.length ? taskGroupHeading(uiText("实时任务"), live.length) + liveCards(live) : '');
  const empty = filtered ? uiText("没有符合筛选条件的任务。") : uiText("暂无任务。");
  paintHTML($('#sessions-history', app), offline.length
    ? taskGroupHeading(uiText("未运行的任务"), offline.length) + `<task-grid class="cards">${offline.map(offlineCard).join('')}</task-grid>`
    : live.length ? '' : `<div class="panel empty">${empty}</div>`);
  bindCardActions(app);
  if (enteringList && state.taskListReturn) {
    const saved = state.taskListReturn;
    state.taskListReturn = null;
    const link = [...app.querySelectorAll('a.card')].find(card => card.hash === saved.hash);
    if (link) {
      link.focus({preventScroll:true});
      window.scrollBy(0, link.getBoundingClientRect().top - saved.top);
    }
  }
}

function snapshotLabel(status, live = false) {
  if (live && (!status || status === 'present')) return '';
  const labels = { present: uiText("快照已保存"), missing: uiText("快照缺失"), incomplete: uiText("快照不完整"), unavailable: uiText("快照无法检查"), invalid_id: uiText("会话 ID 无效") };
  return labels[status] || uiText("历史");
}

function snapshotPill(status, live = false) {
  const label = snapshotLabel(status, live);
  return label ? `<span class="pill">${esc(label)}</span>` : '';
}

function offlineCard(x) {
  const status = x.card?.deleting ? `<span class="pill">${uiText("待完成删除")}</span>`
    : x.card && !x.sessionId ? `<span class="pill">${uiText("未启动")}</span>` : snapshotPill(x.snapshotState);
  return cardSummary({
    row:x, card:x.card, status, when:x.lastSeen, failed:x.failed,
  });
}

/* ---------- session detail ---------- */
async function renderDetail(chatId) {
  const app = $('#app');
  // Bind the route target before awaiting: a snapshot arriving during the
  // fetch must not be matched against the previous chat.
  state.detailChat = chatId;
  state.detail = null;
  state.detailFetching = false;
  const requestedAt = Date.now();
  let detail;
  try { detail = await api('/api/sessions/' + encodeURIComponent(chatId) + '?results=latest&turns=' + turnPageSize()); }
  catch (e) {
    if (state.detailChat === chatId) app.innerHTML = pageError(uiText("任务详情"), e);
    return;
  }
  if (state.detailChat !== chatId) return; // navigated away meanwhile
  if (redirectDeletedConversation(detail)) return;
  state.detailRequestedAt = requestedAt;
  state.detail = detail;
  paintDetail(false);
  if (state.taskListReturn) window.scrollTo(0, 0);
  // Keep the table current while the view stays open.
  startDetailRefresh();
}

// The original conversation also serves as the task URL. After deletion
// that URL takes the user to a surviving conversation.
function redirectDeletedConversation(detail) {
  const threads = detail.conversations;
  if (detail.chatId !== detail.card?.key || !threads?.length || threads.some(c => c.key === detail.chatId)) return false;
  location.replace('#/session/' + encodeURIComponent(threads[0].key));
  return true;
}

async function previewHistoryCleanup(detail, trigger) {
  const chat = detail.chatId;
  const cardId = detail.card.id;
  const path = '/api/sessions/' + encodeURIComponent(chat) + '/history-cleanup';
  const here = () => state.detail?.chatId === chat && state.detail.card?.id === cardId;
  trigger.disabled = true;
  try {
    const {turns,revision} = await api(path + '?cardId=' + encodeURIComponent(cardId));
    if (!here()) return;
    if (!turns.length) {
      window.alert(uiText("当前对话没有可清理的失效轮次。"));
      return;
    }
    const conv = detail.conversations?.find(c => c.key === chat);
    showCardDialog({
      title:uiText("清理失效轮次"),
      description:uiText("将从「{name}」删除以下 {n} 条录制目录缺失的轮次索引。此操作无法撤销。", {name:conv ? conversationTitle(conv) : detail.card.title,n:turns.length}),
      items:turns.map(turn => new Date(turn.finishedAt).toLocaleString(uiLocale) + ' · ' + turn.id),
      confirm:uiText("确认清理"), pending:uiText("清理中…"),
      submit:async () => {
        await mutateCard(path,'POST',{cardId,revision});
        const thread = chatThreads.get(chatThreadKey(chat,cardId));
        if (thread) {
          const deleted = new Set(turns.map(turn => turn.id));
          thread.local = thread.local.filter(turn => !deleted.has(turn.id));
          thread.history = new Map();
          thread.synced = null;
        }
      }
    },trigger);
  } catch (err) {
    if (here()) window.alert(err.message);
  } finally { trigger.disabled = false; }
}

function conversationTitle(conversation) {
  return conversation.defaultTitle ? uiText("初始对话") : conversation.title;
}

const seenConversations = new Map();

function seenSequence(threadId) {
  const cached = seenConversations.get(threadId) || 0;
  try { return Math.max(cached, Number(localStorage.getItem('neko.seen.' + threadId)) || 0); }
  catch { return cached; }
}

function markConversationSeen(threadId, sequence) {
  if (document.hidden || !sequence || sequence <= seenSequence(threadId)) return;
  seenConversations.set(threadId, sequence);
  try { localStorage.setItem('neko.seen.' + threadId, String(sequence)); } catch {}
}

document.addEventListener('visibilitychange', () => {
  if (!document.hidden) $('#chat-log')?.onscroll?.();
});
window.addEventListener('storage', event => {
  if (event.key?.startsWith('neko.seen.') && state.detail) paintDetail(true);
});

const conversationOrders = new Map();

function bindConversationOrder(tabs, cardId) {
  if (!tabs || tabs.orderBound) return;
  tabs.orderBound = true;
  // Apply the saved order only on mount. Live refreshes can then reuse the
  // original HTML template without resetting focus or horizontal scrolling.
  if (!conversationOrders.has(cardId)) {
    let order;
    try { order = JSON.parse(localStorage.getItem('neko.tabs.' + cardId)); } catch {}
    conversationOrders.set(cardId, Array.isArray(order) ? order : []);
  }
  const byKey = new Map(Array.from(tabs.children, tab => [tab.dataset.key, tab]));
  for (const key of [...conversationOrders.get(cardId)].reverse()) {
    const tab = byKey.get(key);
    if (tab && tab !== tabs.firstElementChild) tabs.insertBefore(tab, tabs.firstElementChild);
  }
  function movesRight(source, target) {
    return source.compareDocumentPosition(target) & Node.DOCUMENT_POSITION_FOLLOWING;
  }
  function move(source, target) {
    if (!target || source === target) return;
    tabs.insertBefore(source, movesRight(source, target) ? target.nextElementSibling : target);
    const order = Array.from(tabs.children, tab => tab.dataset.key);
    conversationOrders.set(cardId, order);
    try { localStorage.setItem('neko.tabs.' + cardId, JSON.stringify(order)); } catch {}
    source.scrollIntoView({block:'nearest', inline:'nearest'});
  }
  let source, target;
  function clear() {
    source?.classList.remove('dragging');
    target?.classList.remove('drop-before', 'drop-after');
    source = target = null;
  }
  tabs.ondragstart = event => {
    source = event.target.closest('a[draggable="true"]')?.parentElement;
    if (!source) return;
    event.dataTransfer.clearData();
    event.dataTransfer.setData('application/x-neko-tab', source.dataset.key);
    event.dataTransfer.effectAllowed = 'move';
    source.classList.add('dragging');
  };
  tabs.ondragover = event => {
    if (!source) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = 'move';
    const next = event.target.closest('.conversation-tab');
    if (next === target) return;
    target?.classList.remove('drop-before', 'drop-after');
    target = next;
    if (target && target !== source) {
      target.classList.add(movesRight(source, target) ? 'drop-after' : 'drop-before');
    }
  };
  tabs.ondrop = event => {
    if (!source) return;
    event.preventDefault();
    move(source, event.target.closest('.conversation-tab'));
    clear();
  };
  tabs.ondragend = clear;
  tabs.onkeydown = event => {
    if (!event.altKey || !event.shiftKey || !['ArrowLeft','ArrowRight'].includes(event.key)) return;
    const tab = event.target.closest('a[draggable="true"]')?.parentElement;
    if (!tab) return;
    event.preventDefault();
    move(tab, event.key === 'ArrowLeft' ? tab.previousElementSibling : tab.nextElementSibling);
    event.target.focus();
  };
}

function conversationNavigation(detail, live) {
  const manual = detail.card?.source === 'dashboard';
  if (!manual && !(detail.card?.source === 'external' && detail.conversations?.length > 1)) return '';
  const writable = manual && detail.cardManagement && !detail.card.deleting;
  const sortable = manual && !detail.card.deleting && detail.conversations?.length > 1;
  const hint = sortable ? ' · ' + uiText("拖动排序，或按 Alt + Shift + 左右方向键移动") : '';
  const tabs = (detail.conversations || []).map(c => {
    const active = c.key === detail.chatId;
    const title = conversationTitle(c);
    const deleteLabel = c.deleting ? uiText("重试删除对话") : uiText("删除对话");
    let disabledReason = '';
    if (active && writable && !c.deleting) {
      if (!detail.conversations.some(other => other.key !== c.key && !other.deleting)) {
        disabledReason = uiText("这是任务的最后一段对话，无法单独删除");
      } else if (live && ['starting','running','waiting'].includes(live.state)) {
        disabledReason = uiText("请在当前轮次结束后删除");
      }
    }
    const controls = active && writable ? `<span class="conversation-actions">
      <button id="rename-conversation" type="button" title="${uiText("对话改名")}" aria-label="${esc(uiText("对话改名：") + title)}" ${c.deleting ? 'disabled' : ''}>
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="m15 5 4 4M4 20l4-1L20 7a2.8 2.8 0 0 0-4-4L4 15z"/></svg></button>
      <button id="delete-conversation" type="button" title="${disabledReason || deleteLabel}" aria-label="${esc(deleteLabel + '：' + title)}" ${disabledReason ? `disabled aria-description="${esc(disabledReason)}"` : ''}>
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13M10 10v7m4-7v7"/></svg></button>
      </span>` : '';
    const unread = !active && (detail.conversationCompletions?.[c.key] || 0) > seenSequence(chatThreadKey(c.key, detail.card.id));
    return `<span data-key="${esc(c.key)}" class="conversation-tab${unread ? ' unread' : ''}"><a ${sortable ? 'draggable="true" aria-keyshortcuts="Alt+Shift+ArrowLeft Alt+Shift+ArrowRight"' : ''} href="#/session/${encodeURIComponent(c.key)}" title="${esc(title + hint)}"
      ${active ? 'aria-current="page"' : ''}><span class="conversation-title">${esc(title)}</span>${unread ? `<span class="conversation-unread">${uiText("未读")}</span>` : ''}</a>${controls}</span>`;
  }).join('');
  return `<nav class="conversation-nav" aria-label="${uiText("任务对话")}"><div class="conversation-tabs" ${sortable ? 'data-sortable' : ''}>${tabs}</div>
    ${writable ? `<button id="new-conversation" type="button"><span aria-hidden="true">＋</span> ${uiText("新建对话")}</button>` : ''}</nav>`;
}

function paintDetail(liveOnly) {
  const d = state.detail;
  if (!d) return;
  const app = $('#app');
  const useStream = state.liveAt && state.liveAt >= state.detailRequestedAt;
  const live = useStream ? state.live[d.chatId] : d.live;
  const cur = live?.current;
  const ctx = live?.context;
  const turns = d.turnsList || [];
  const totalTurns = d.turnTotal ?? turns.length;
  void liveOnly;

  const contextFraction = ctx?.budget ? Math.max(0, Math.min(1, ctx.percentUsed || ctx.used / ctx.budget || 0)) : null;
  const contextTone = contextFraction > .85 ? 'red' : contextFraction > .65 ? 'gold' : 'teal';
  const currentConversation = d.conversations?.find(c => c.key === d.chatId);
  const conversationNav = conversationNavigation(d, live);
  const back = `<a class="backlink" href="#/sessions">${uiText("← 任务")}</a>`;
  const actions = `<div class="page-actions">${back}${d.card ? renameButton(d.card, d.cardManagement, true) + deleteButton(d.card, d.chatId, d.cardManagement, true) : ''}</div>`;
  const head = pageHeading(d.card?.title || d.chatId, actions);
  const summary = `<section class="panel detail-head">
    <div class="panel-h"><h3>${uiText("会话概况")}</h3>${cardBadge(d.card)}</div>
    <div class="detail-identity">
      <div class="detail-badges">
        <strong class="detail-model" aria-label="${uiText("当前模型")}">${esc((live ? live.model : d.model) || uiText("模型未知"))}</strong>
        ${live?.reasoningEffort ? `<span class="pill" title="${uiText("思考强度")}">${esc(effortLabel(live.reasoningEffort))}</span>` : ''}
        ${(d.card && !live && !d.sessionId ? `<span class="pill">${uiText("未启动")}</span>` : statePill(live?.state || 'dead'))}
        ${snapshotPill(live ? live.snapshotState : d.snapshotState, !!live)}
        ${cur ? `<span class="pill run"><span data-elapsed>${fmtDuration(Date.now() - new Date(cur.startedAt).getTime())}</span> · ${esc(cur.phase || 'running')}</span>` : ''}
      </div>
      ${d.cardWriteHint ? `<p class="card-write-hint">${esc(uiText(d.cardWriteHint))}</p>` : ''}
      <dl class="detail-meta">
        ${currentConversation?.roleName ? `<dt>${uiText("对话角色")}</dt><dd>`+esc(currentConversation.roleId==='default' ? uiText(currentConversation.roleName) : currentConversation.roleName)+'</dd>' : ''}
        <dt>${uiText("会话 ID")}</dt><dd>${esc((live ? live.sessionId : d.sessionId) || '—')}</dd>
        ${d.card?.workspace ? `<dt>${uiText("工作区")}</dt><dd><a class="backlink" href="#/workspaces/${encodeURIComponent(d.card.workspace.id)}">${esc(d.card.workspace.name)}</a></dd>` : ''}
        <dt>${uiText("工作目录")}</dt><dd>${esc(live?.cwd || d.workspacePath || d.card?.workspace?.path || '—')}</dd>
      </dl>
      <dl class="detail-process">
        <div><dt>PID</dt><dd>${live?.pid || '—'}</dd></div>
        <div><dt>${uiText("重启")}</dt><dd>${live?.restarts ?? '—'}</dd></div>
        <div><dt>${uiText("版本")}</dt><dd>${esc(live?.nekocodeVersion || '—')}</dd></div>
      </dl>
    </div>
    <div class="detail-usage">
      <dl class="detail-counts">
        <div><dt>${uiText("轮次")}</dt><dd>${live?.turns ?? d.turns ?? 0}</dd></div>
        <div><dt>${uiText("失败")}</dt><dd>${live?.failedTurns ?? d.failed ?? 0}</dd></div>
        <div><dt>${uiText("输入 token")}</dt><dd>${fmtTokens(live?.tokens?.input ?? d.tokensIn)}</dd></div>
        <div><dt>${uiText("输出 token")}</dt><dd>${fmtTokens(live?.tokens?.output ?? d.tokensOut)}</dd></div>
      </dl>
      <div class="detail-context"><span>${uiText("上下文占用")}</span><span>${contextFraction === null ? '—' : `${fmtTokens(ctx.used)} / ${fmtTokens(ctx.budget)} · ${Math.round(contextFraction * 100)}%`}</span></div>
      ${contextFraction === null ? '' : `<div class="detail-meter" aria-hidden="true"><i style="width:${100*contextFraction}%;background:var(--${contextTone})"></i></div>`}
    </div>
  </section>`;

  const left = `<div class="grid">
    <section class="panel">
      <div class="panel-h">
        <h3>${uiText("执行流水")}</h3>
        <span class="faint mono" style="font-size:12px">${cur ? `${uiText("本轮 ·")} ` + ts(live.lastActivityAt) : (live?.last || turns.length ? uiText("最近完成") : uiText("等待运行"))}</span>
      </div>
      ${feedHTML(live, turns)}
    </section>
    <section class="panel">
      <div class="panel-h"><h3>${uiText("轮次明细")}</h3>${d.cardManagement && d.card && !d.card.deleting && totalTurns ? `<button id="cleanup-turns" class="card-action" type="button">${uiText("清理失效轮次")}</button>` : ''}<span class="faint mono" style="font-size:12px">${turns.length} / ${totalTurns}</span></div>
      ${turnStrip(cur ? 'cur' : 'last', cur, live?.last || turns[0])}
      ${turnsTable(turns)}
      ${totalTurns > turns.length ? `<nav class="history-pages"><a href="#/turns/${encodeURIComponent(d.chatId)}/2">${uiText("查看更早轮次 →")}</a></nav>` : ''}
    </section>
  </div>`;

  const right = `<div class="grid detail-sidebar">
    ${summary}
    <section class="panel">
      <div class="panel-h"><h3>${uiText("上下文构成")}</h3><span class="faint mono" style="font-size:12px">${ctx ? 'budget ' + fmtTokens(ctx.budget) : uiText("未知")}</span></div>
      <div style="padding:12px 14px 14px">
        ${ctx ? contextHTML(ctx) : `<div class="empty" style="padding:16px 0">${live && live.state === 'running' ? uiText("正在等待上下文数据…") : uiText("尚未收到上下文数据")}</div>`}
      </div>
    </section>
  </div>`;

  rememberScroll();
  pruneScrollMemory();
  const panels = `<div class="split2" style="margin-top:14px">${left}${right}</div>`;
  if (d.chatEnabled || turns.length) {
    // SSE refreshes the metrics every second. Leave the form mounted so a
    // repaint never interrupts focus, text selection or IME composition.
    if (!$('#detail-panels', app) || app.dataset.chat !== chatThreadKey(d.chatId, d.card?.id) || !!$('#chat-form', app) !== !!d.chatEnabled ||
        !!$('#chat-role', app) !== !!(d.roleSelectionEnabled && d.chatEnabled) || !!$('#chat-model', app) !== !!(d.modelSelectionEnabled && d.chatEnabled)) {
      app.innerHTML = '<div class="detail-workspace"><div id="detail-summary"></div><div id="detail-chat"></div></div><div id="detail-panels"></div>';
      app.dataset.chat = chatThreadKey(d.chatId, d.card?.id);
      mountChat($('#detail-chat', app), d.chatId, d.card?.id, d.modelSelectionEnabled && d.chatEnabled, d.chatEnabled, d.roleSelectionEnabled && d.chatEnabled);
      if(d.roleSelectionEnabled && d.chatEnabled) mountRolePicker($('#detail-chat', app),d);
      if (d.chatEnabled && d.modelSelectionEnabled) mountModelPicker($('#detail-chat', app), d);
    }
    if (d.chatEnabled && d.modelSelectionEnabled) updateModelPicker($('#detail-chat', app), d, live);
    if(d.roleSelectionEnabled && d.chatEnabled) updateRolePicker($('#detail-chat',app), d, live);
    updateStopButton(app, d, cur);
    syncChatHistory(app.dataset.chat, d);
    const hint = $('#chat-hint', app);
    if (hint) hint.textContent = (live ? live.snapshotState : d.snapshotState) === 'missing'
      ? uiText("原快照缺失，空闲后发送将新建会话。") : (d.card?.source === 'external' ? uiText("后台追问仅在本任务中显示。事件结果按来源配置投递。") : d.card?.source === 'dashboard' ? uiText("这个任务的对话和执行结果仅在管理后台显示。") : uiText("与企微共用此会话。本轮直接回复显示在后台，独立任务复核沿用企微投递。"));
    paintHTML($('#detail-summary', app), head + executionPanel(d));
    paintHTML($('#detail-conversations', app), conversationNav);
    paintHTML($('#detail-panels', app), panels);
  } else {
    app.innerHTML = '<div id="detail-summary">' + head + executionPanel(d) + '</div>' +
      (conversationNav ? '<section class="panel">' + conversationNav + '</section>' : '') + panels;
  }
  for (const button of app.querySelectorAll('[data-redeliver]')) {
    button.onclick = async () => {
      button.disabled = true;
      try {
        await mutateCard('/api/sessions/' + encodeURIComponent(d.chatId) + '/executions/' + encodeURIComponent(button.dataset.redeliver) + '/redeliver', 'POST', {cardId:d.card.id});
        if (state.detailChat === d.chatId) await refreshDetail();
      } catch (e) { window.alert(e.message); } finally { button.disabled = false; }
    };
  }
  const cleanup = $('#cleanup-turns', app);
  if (cleanup) cleanup.onclick = () => previewHistoryCleanup(d, cleanup);
  bindConversationOrder($('.conversation-tabs[data-sortable]', app), d.card?.id);
  const addDialog = $('#new-conversation', app);
  if (addDialog) addDialog.onclick = () => newConversation(d.card, addDialog);
  const renameThread = $('#rename-conversation', app);
  if (renameThread) renameThread.onclick = () => showCardDialog({
    title:uiText("对话改名"), label:uiText("对话名称"), initial:conversationTitle(currentConversation), confirm:uiText("保存"), pending:uiText("保存中…"),
    submit:title => mutateCard('/api/sessions/' + encodeURIComponent(d.chatId) + '/conversation', 'PATCH', {cardId:d.card.id,title})
  },renameThread);
  const deleteThread = $('#delete-conversation', app);
  if (deleteThread && !deleteThread.disabled) deleteThread.onclick = () => showCardDialog({
    title:uiText("删除对话"), description:`${uiText("将删除「")}${conversationTitle(currentConversation)}${uiText("」及其绑定的 NekoCode 会话、录制和轮次历史。此操作无法撤销。")}`,
    confirm:uiText("删除对话"), pending:uiText("删除中…"), submit:async () => {
      await mutateCard('/api/sessions/' + encodeURIComponent(d.chatId) + '/conversation', 'DELETE', {cardId:d.card.id,sessionId:live?.sessionId || d.sessionId || ''});
      chatThreads.delete(chatThreadKey(d.chatId,d.card.id));
      return '#/session/' + encodeURIComponent(d.card.key);
    }
  },deleteThread);
  const rename = $('#rename-card', app);
  if (d.cardManagement && !d.card?.deleting && rename) rename.onclick = () => renameCard(d.card, rename);
  const remove = $('#delete-card', app);
  if (d.cardManagement && remove) remove.onclick = () => deleteCard(d.card, d.chatId, live?.sessionId || d.sessionId || '', remove);
  restoreScroll();
  // The turn list is rebuilt on every repaint, so its rows need binding each
  // time; the helper skips rows that are already wired.
  bindTurnRows(app);
  // Keep the in-flight elapsed time ticking without waiting for the next
  // snapshot. The span is re-created on every repaint, so the ticker only
  // updates it when it still belongs to this turn.
  tickTurnClock(cur);
}

const chatThreads = new Map();
// Load newest first so a long conversation opens immediately. Older pages
// are prepended automatically. Polls only read newly settled turns.
async function syncChatHistory(threadId, detail) {
  const thread = chatThreads.get(threadId);
  const history = thread.history;
  const head = detail.turnsList?.[0]?.id;
  const total = detail.turnTotal ?? detail.turnsList?.length ?? 0;
  thread.detail = detail;
  if (thread.pending || thread.loading === history || Date.now() < thread.retryAt) return;
  if (thread.synced?.head === head && thread.synced?.total === total) return;
  if (!head) {
    history.clear();
    thread.synced = {head, total};
    thread.notice = '';
    repaintChat(threadId);
    return;
  }
  const active = () => thread.history === history && chatThreads.get(threadId) === thread;
  thread.loading = history;
  thread.retryAt = 0;
  const seen = new Set();
  const fetchPages = async after => {
    let number = total;
    let before = '';
    do {
      const query = before ? 'before=' + encodeURIComponent(before) : 'through=' + encodeURIComponent(head);
      const page = await api('/api/sessions/' + encodeURIComponent(detail.chatId) + '/messages?' + query +
        (after ? '&after=' + encodeURIComponent(after) : ''));
      if (!active()) return;
      for (const turn of page.turns) {
        turn.number = number--;
        seen.add(turn.id);
        history.set(turn.id, turn);
      }
      thread.local = thread.local.filter(turn => !hasRecordedReply(history, turn));
      thread.notice = page.next ? uiText("正在加载更早的消息…") : '';
      repaintChat(threadId);
      before = page.next;
    } while (before);
  };
  try {
    if (!history.size) {
      thread.notice = uiText("正在加载对话记录…");
      repaintChat(threadId);
    }
    const previous = thread.synced;
    if (previous?.head && head !== previous.head && total > previous.total) {
      await fetchPages(previous.head);
    }
    // A rebuild, deletion or concurrent insertion can change older records.
    // Reconcile against a complete snapshot if the incremental count differs.
    if (active() && (!seen.has(head) || history.size !== total)) {
      seen.clear();
      await fetchPages('');
      if (!active()) return;
      for (const id of history.keys()) if (!seen.has(id)) history.delete(id);
    }
    if (active()) thread.synced = {head, total};
  } catch {
    if (active()) {
      thread.notice = uiText("对话记录读取失败，稍后自动重试。");
      thread.retryAt = Date.now() + HISTORY_REFRESH_MS;
    }
  } finally {
    if (active()) {
      thread.loading = null;
      repaintChat(threadId);
      if (thread.detail && thread.detail !== detail) syncChatHistory(threadId, thread.detail);
    }
  }
}

function repaintChat(threadId) {
  const app = $('#app');
  const log = $('#chat-log', app);
  if (log && app.dataset.chat === threadId) paintChatMessages($('#chat-send', app), log, chatThreads.get(threadId));
}

function updateStopButton(panel, detail, current) {
  const stop = $('#chat-stop', panel);
  if (!stop) return;
  const send = $('#chat-send', panel);
  const cardId = detail.card?.id;
  const thread = chatThreads.get(chatThreadKey(detail.chatId, cardId));
  const active = !!(cardId && current?.interruptible && current.userUuid && current.run_id);
  stop.hidden = !active;
  send.hidden = active;
  if (!active) {
    stop.onclick = null;
    thread.stopping = null;
    return;
  }
  const {userUuid, run_id:runId} = current;
  const paint = () => {
    stop.disabled = thread.stopping === userUuid;
    $('#chat-stop-label', panel).textContent = stop.disabled ? uiText("停止中…") : uiText("停止");
  };
  paint();
  stop.onclick = async () => {
    if (thread.stopping === userUuid) return;
    thread.stopping = userUuid;
    paint();
    try {
      await mutateCard('/api/sessions/' + encodeURIComponent(detail.chatId) + '/interrupt', 'POST', {cardId,userUuid,runId});
    } catch (error) {
      if (thread.stopping !== userUuid) return;
      thread.stopping = null;
      if (state.detail?.chatId === detail.chatId) {
        paintDetail(true);
        window.alert(error.message);
      }
    }
  };
}

function mountChat(panel, chatId, cardId, modelSelection, writable, roleSelection) {
  const threadId = chatThreadKey(chatId, cardId);
  let thread = chatThreads.get(threadId);
  if (!thread) {
    thread = {draft:'', history:new Map(), local:[], pending:false};
    chatThreads.set(threadId, thread);
  }
  panel.innerHTML = `<section class="panel chat-reader"><div class="panel-h chat-heading"><div id="detail-conversations"></div><div class="chat-heading-main"><h3>${uiText("对话记录")}</h3>
        <button type="button" id="chat-latest" aria-controls="chat-log" hidden>${uiText("↓ 回到最新")}</button></div>
      <div class="chat-toolbar">
      ${roleSelection ? `<div class="chat-settings"><label class="model-caption" for="chat-role">${uiText("角色")}</label><div class="chat-model">
        <span id="role-current" class="model-current" aria-hidden="true"></span>
        <select id="chat-role" aria-label="${uiText("对话角色")}" aria-describedby="role-status" disabled></select></div><span class="model-status" id="role-status" role="status"></span></div>` : ''}
      ${modelSelection ? `<div class="chat-settings"><span class="model-caption">${uiText("模型")}</span><div class="chat-model">
          <svg class="model-icon" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round" aria-hidden="true"><path d="m10 3 7 4-7 4-7-4 7-4Zm-7 7 7 4 7-4M3 13l7 4 7-4"/></svg>
          <span id="model-current" class="model-current" aria-hidden="true">${uiText("读取模型…")}</span>
          <span id="model-default" class="model-default" aria-hidden="true" hidden>${uiText("默认")}</span>
          <select id="chat-model" aria-label="${uiText("对话模型")}" aria-describedby="model-status" disabled><option>${uiText("正在读取模型…")}</option></select></div><span class="model-status" id="model-status" role="status"></span></div>
        <div class="chat-settings" id="chat-effort-field" hidden><span class="model-caption">${uiText("思考")}</span><div class="chat-model">
          <span id="effort-current" class="model-current" aria-hidden="true"></span>
          <span id="effort-default" class="model-default" aria-hidden="true" hidden>${uiText("默认")}</span>
          <select id="chat-effort" aria-label="${uiText("思考强度")}" aria-describedby="effort-status" disabled></select></div><span class="model-status" id="effort-status" role="status"></span></div>` : ''}</div></div>
    <div class="chat-viewport">
      <div class="chat-messages" id="chat-log" role="log" aria-label="${uiText("对话记录")}" aria-live="polite" tabindex="0"></div>
    </div></section>
    ${writable ? `<form id="chat-form" class="panel chat-compose" aria-label="${uiText("发送消息")}">
      <textarea id="chat-input" aria-label="${uiText("消息内容")}" placeholder="${cardId ? uiText("输入消息，或直接粘贴图片…") : uiText("输入要发给 NekoCode 的消息…")}" rows="3"></textarea>
      ${cardId ? '<div class="attach-list" id="attach-list"></div><div id="attach-status" role="status"></div>' : ''}
      <div class="chat-actions">
        ${cardId ? `<button type="button" id="attach-pick"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="m21.4 11.6-9.2 9.2a6 6 0 0 1-8.5-8.5L13.6 2.4a4 4 0 0 1 5.7 5.7l-10 10a2 2 0 0 1-2.8-2.8l9.2-9.2"/></svg>${uiText("附件")}</button>
          <input id="attach-input" type="file" multiple hidden>` : ''}
        <span class="chat-hint" id="chat-hint"></span>
        <button id="chat-stop" type="button" hidden><svg viewBox="0 0 16 16" aria-hidden="true"><rect x="3" y="3" width="10" height="10" rx="1.5" fill="currentColor" stroke="none"/></svg><span id="chat-stop-label">${uiText("停止")}</span></button>
        <button id="chat-send" type="submit" title="${uiText("Enter 发送，Ctrl+Enter 或 ⌘+Enter 换行")}" aria-keyshortcuts="Enter">${uiText("发送")}<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 19V5m-6 6 6-6 6 6"/></svg></button>
      </div>
    </form>` : ''}`;
  const input = $('#chat-input', panel);
  const button = $('#chat-send', panel);
  const log = $('#chat-log', panel);
  const latest = $('#chat-latest', panel);
  log.onscroll = () => {
    log.dataset.scrollable = String(log.scrollHeight > log.clientHeight);
    latest.hidden = atChatBottom(log);
    if (latest.hidden && state.detail?.chatId === chatId && $('#chat-log', $('#app')) === log) {
      markConversationSeen(threadId, thread.latestRendered);
    }
  };
  latest.onclick = () => {
    log.focus({preventScroll:true});
    log.scrollTop = log.scrollHeight;
    log.onscroll();
  };
  paintChatMessages(button, log, thread, true);
  if (!writable) return;
  input.onkeydown = event => {
    if (event.key !== 'Enter' || event.altKey || event.isComposing || event.keyCode === 229) return;
    event.preventDefault();
    if (event.shiftKey) return;
    if (event.ctrlKey || event.metaKey) {
      input.setRangeText('\n', input.selectionStart, input.selectionEnd, 'end');
      thread.draft = input.value;
    } else if (!event.repeat) {
      input.form.requestSubmit();
    }
  };
  input.value = thread.draft;
  input.oninput = () => { thread.draft = input.value; };
  const picker = $('#attach-input', panel);
  thread.files ||= [];
  const paintFiles = () => {
    const list = $('#attach-list', panel);
    if (!list) return;
    list.innerHTML = thread.files.map((file, i) => `<button type="button" class="attach-item" data-remove="${i}" aria-label="${uiText("移除")} ${esc(file.name)}"><span>${esc(file.name)}</span> ×</button>`).join('');
    list.querySelectorAll('[data-remove]').forEach(item => {
      item.onclick = () => {
        thread.files.splice(Number(item.dataset.remove), 1);
        $('#attach-status', panel).textContent = '';
        paintFiles();
        $('#attach-pick', panel).focus();
      };
    });
  };
  if (picker) {
    $('#attach-pick', panel).onclick = () => picker.click();
    const addFiles = incoming => {
      const files = thread.files.concat(incoming);
      const error = files.length > 8 ? uiText("一次最多发送 8 个附件") :
        files.some(file => file.size > 20 * 1024 ** 2) ? uiText("单个附件上限 20 MiB") :
        files.reduce((n, file) => n + file.size, 0) > 32 * 1024 ** 2 ? uiText("附件合计上限 32 MiB") : '';
      $('#attach-status', panel).textContent = error;
      if (!error) { thread.files = files; paintFiles(); }
    };
    picker.onchange = () => {
      addFiles(Array.from(picker.files));
      picker.value = '';
    };
    input.onpaste = event => {
      const data = event.clipboardData;
      if (!data) return;
      let images = Array.from(data.files || []).filter(file => file.type.startsWith('image/'));
      if (!images.length) {
        images = Array.from(data.items || [])
          .filter(item => item.kind === 'file' && item.type.startsWith('image/'))
          .map(item => item.getAsFile()).filter(Boolean);
      }
      if (!images.length) return;
      if (!data.getData('text/plain')) event.preventDefault();
      addFiles(images.map(file => {
        if (file.name) return file;
        const ext = file.type.slice(6).split('+')[0].replace(/[^a-z0-9]/gi, '');
        return new File([file], uiText("粘贴图片") + (ext ? '.' + ext : ''), {type:file.type});
      }));
    };
    paintFiles();
  }
  $('#chat-form', panel).onsubmit = event => {
    event.preventDefault();
    if (!button.hidden) return send(input.value.trim(), thread.files, false);
  };
  thread.retry = async turn => {
    if (thread.pending || thread.restoringFiles || thread.changingRole || thread.changingModel || thread.changingEffort) return;
    const original = thread.retryInputs?.get(turn.id || turn.localKey);
    if (original || !turn.attachments?.length) {
      return send(original?.text ?? turn.userInput, original?.files || [], true);
    }
    const files = [];
    thread.restoringFiles = true;
    repaintChat(threadId);
    try {
      for (const [index,name] of turn.attachments.entries()) {
        const response = await fetch(turnAttachmentURL(turn.id,index), {redirect:'error'});
        if (!response.ok) throw new Error(uiError((await response.json()).error));
        files.push(new File([await response.blob()],name));
      }
    } catch (err) {
      window.alert(uiText("无法读取原附件，重试未发送。") + ' ' + err.message);
      return;
    } finally {
      thread.restoringFiles = false;
      repaintChat(threadId);
    }
    if ($('#chat-log', $('#app')) === log) {
      return send(recordedUpload(turn.userInput,turn.attachments).text,files,true);
    }
  };
  async function send(text, files, retry) {
    if ((!text && !files.length) || thread.pending || thread.restoringFiles || thread.changingRole || thread.changingModel || thread.changingEffort) return;
    const headers = {Accept:'application/x-ndjson'};
    let body;
    if (files.length) {
      body = new FormData();
      body.set('text', text);
      body.set('cardId', cardId);
      for (const file of files) body.append('files', file);
    } else {
      headers['Content-Type'] = 'application/json';
      body = JSON.stringify({text, cardId});
    }
    if (!retry) {
      thread.files = [];
      thread.draft = input.value = '';
      paintFiles();
      if (picker) $('#attach-status', panel).textContent = '';
    }
    const startedAt = Date.now();
    const sent = {localKey:'local:' + (thread.nextKey = (thread.nextKey || 0) + 1),
      userInput:text, picked:files.map(file => file.name), startedAt, finishedAt:startedAt};
    thread.local.push(sent);
    thread.pending = true;
    thread.preview = new Map();
    paintChatMessages(button, log, thread);
    if (modelSelection) {
      $('#chat-model', panel).disabled = true;
      const effortSelect = $('#chat-effort', panel);
      if (effortSelect) effortSelect.disabled = true;
    }
    if (roleSelection) $('#chat-role',panel).disabled = true;
    try {
      const response = await fetch('/api/sessions/' + encodeURIComponent(chatId) + '/messages', {
        method:'POST', headers, body
      });
      if (response.status === 401) throw new Error(uiText("登录已过期，请重新登录后查看轮次记录。"));
      if (!response.ok) throw new Error(uiError((await response.json()).error) || uiText("提交失败"));
      const data = await readChatReply(response, edits => {
        for (const {id, text, replace, reset} of edits) {
          if (reset) {
            thread.preview.clear();
            continue;
          }
          thread.preview.set(id, replace ? text : (thread.preview.get(id) || '') + text);
        }
        const app = $('#app');
        const log = $('#chat-log', app);
        if (log && app.dataset.chat === threadId) paintChatPreview(log, thread);
      });
      sent.id = data.turnId;
      if (sent.id) sent.localKey = 'turn:' + sent.id;
      sent.attachments = data.attachments;
      sent.finishedAt = Date.parse(data.finishedAt) || sent.finishedAt;
      sent.isError = data.isError;
      sent.stopReason = data.stopReason;
      if (data.stopReason === 'cancelled') {
        sent.assistantReply = previewText(thread) || data.reply;
      } else sent.assistantReply = data.reply || uiText("本轮已完成，没有文本回复。");
    } catch (err) {
      sent.partial = previewText(thread);
      sent.requestError = err.message || uiText("请检查轮次记录。");
    } finally {
      if ((sent.isError || sent.requestError) && files.length) {
        thread.retryInputs ||= new Map();
        thread.retryInputs.set(sent.id || sent.localKey, {text, files});
      }
      thread.pending = false;
      thread.local = thread.local.filter(turn => !hasRecordedReply(thread.history, turn));
      thread.preview = null;
      const app = $('#app');
      const active = $('#detail-chat', app);
      if (active && app.dataset.chat === threadId) {
        paintChatMessages($('#chat-send', active), $('#chat-log', active), thread);
        if (state.detail?.chatId === chatId) paintDetail(true);
      }
    }
  }
}

function updateRolePicker(panel,detail,live) {
  const select=$('#chat-role',panel);
  const conv=detail.conversations?.find(c=>c.key===detail.chatId);
  if(!select || !conv)return;
  const thread=chatThreads.get(chatThreadKey(detail.chatId, detail.card.id));
  const role=thread.changingRole || conv;
  const id=role.roleId || '';
  const label=(role.roleId==='default' ? uiText(role.roleName) : role.roleName) || uiText("默认 Agent");
  if(panel.roleChoicesReady && !Array.from(select.options).some(o=>o.value===id)){
    select.add(new Option(label,id));
    select.lastElementChild.disabled=true;
  }
  select.value=id;
  const current=select.selectedOptions[0]?.text || label;
  $('#role-current',panel).textContent=current;
  const busy=thread.pending || thread.restoringFiles || ['starting','running','waiting'].includes(live?.state);
  const hasAlternative=panel.roleChoicesReady && Array.from(select.options).some(o=>!o.disabled && o.value!==id);
  select.disabled=!hasAlternative || busy || !!thread.changingRole || !!thread.changingModel || !!thread.changingEffort;
  select.parentElement.title=busy?uiText("本轮结束后可切换角色"):current;
  panel.classList.toggle('saving-role',!!thread.changingRole);
  select.setAttribute('aria-busy',String(!!thread.changingRole));
  $('#role-status',panel).textContent=panel.roleError || '';
  $('#chat-send',panel).disabled=!!(thread.pending || thread.restoringFiles || thread.changingRole || thread.changingModel || thread.changingEffort);
}

function mountRolePicker(panel,detail) {
  const {chatId,card}=detail;
  const select=$('#chat-role',panel);
  const thread=chatThreads.get(chatThreadKey(chatId,card.id));
  const repaint=()=>{
    if(panel.isConnected && state.detail?.chatId===chatId && state.detail.card?.id===card.id)paintDetail(true);
  };
  taskRoleChoices({task:chatId}).then(({roles,notice})=>{
    if(!panel.isConnected)return;
    fillRoleOptions(select,roles);
    panel.roleChoicesReady=true;
    panel.roleError=notice;
    repaint();
  });
  select.onchange=async()=>{
    if(select.disabled)return;
    const roleId=select.value;
    thread.changingRole={roleId,roleName:select.selectedOptions[0].text};
    panel.roleError='';
    panel.effortError='';
    repaint();
    try {
      const role=await mutateCard('/api/sessions/'+encodeURIComponent(chatId)+'/role','PUT',{cardId:card.id,roleId});
      if(state.detail?.chatId===chatId && state.detail.card?.id===card.id){
        const conv=state.detail.conversations.find(c=>c.key===chatId);
        if(conv)Object.assign(conv,{roleId:role.roleId,roleName:role.roleName});
        state.detail.roleModel=role.roleModel || '';
        state.settingsRevision=(state.settingsRevision || 0)+1;
      }
    } catch(err){panel.roleError=err.message;}
    finally {thread.changingRole=null;repaint();}
  };
}

function effortLabel(value) {
  const key = String(value || '').trim().toLowerCase();
  const labels = {
    auto: uiText("自动"), none: uiText("关闭思考"), minimal: uiText("极低"), low: uiText("低"),
    medium: uiText("中"), high: uiText("高"), xhigh: uiText("超高"), max: uiText("最大"),
  };
  return labels[key] || value;
}

function activeCatalogModel(catalog, detail, live) {
  if (!catalog?.models?.length) return null;
  const key = detail.roleModel || detail.modelPreference || catalog.active;
  const byName = catalog.models.find(option => option.name === key);
  if (live?.model && (!byName || (!detail.roleModel && !detail.modelPreference && byName.model !== live.model))) {
    const matches = catalog.models.filter(option => option.model === live.model);
    if (matches.length === 1) return matches[0];
  }
  return byName || null;
}

function updateEffortPicker(panel, detail, live) {
  const field = $('#chat-effort-field', panel);
  const select = $('#chat-effort', panel);
  if (!field || !select) return;
  const thread = chatThreads.get(chatThreadKey(detail.chatId, detail.card.id));
  const note = $('#effort-status', panel);
  const current = $('#effort-current', panel);
  const badge = $('#effort-default', panel);
  const activeOption = activeCatalogModel(panel.catalog, detail, live);
  const supported = Array.isArray(activeOption?.reasoning_efforts) ? activeOption.reasoning_efforts : [];
  const rawDefault = String(activeOption?.reasoning_effort || '').trim().toLowerCase();
  const modelDefault = rawDefault === 'auto' ? '' : rawDefault;
  const savedEffort = detail.reasoningEffortPreference || '';
  const visible = !!panel.catalog && (supported.length > 0 || !!savedEffort);
  field.hidden = !visible;
  if (!visible) {
    select.disabled = true;
    note.textContent = '';
    return;
  }
  const values = [''];
  const options = [`<option value="">${uiText("跟随默认 ·")} ${esc(effortLabel(modelDefault || 'auto'))}</option>`];
  if (modelDefault) {
    values.push('auto');
    options.push(`<option value="auto">${esc(uiText("自动"))}</option>`);
  }
  for (const effort of supported) {
    values.push(effort);
    options.push(`<option value="${esc(effort)}">${esc(effortLabel(effort))}</option>`);
  }
  const unavailable = !!savedEffort && !values.includes(savedEffort);
  if (unavailable) {
    options.push(`<option disabled value="${esc(savedEffort)}">${esc(effortLabel(savedEffort))}${uiText("（不可用）")}</option>`);
  }
  paintHTML(select, options.join(''));
  if (select.value !== savedEffort) select.value = savedEffort;
  badge.hidden = !!savedEffort;
  current.textContent = !savedEffort
    ? effortLabel(modelDefault || 'auto')
    : unavailable
      ? effortLabel(savedEffort) + uiText("（不可用）")
      : effortLabel(savedEffort);
  const busy = thread.pending || thread.restoringFiles || live?.state === 'running' || live?.state === 'waiting';
  select.disabled = !panel.catalog || (!supported.length && !savedEffort) || busy || !!thread.changingRole || !!thread.changingModel || !!thread.changingEffort;
  note.textContent = thread.changingEffort ? uiText("正在切换思考强度…") : panel.effortError || '';
  const referenceHint = activeOption?.reasoning_source === 'origin' && activeOption.reasoning_reference
    ? uiText("原厂参考（{ref}），以服务商实际支持为准", {ref: activeOption.reasoning_reference}) : '';
  select.parentElement.title = busy ? uiText("本轮完成后可更换思考强度") : referenceHint || uiText("选择思考强度");
}

function updateModelPicker(panel, detail, live) {
  const select = $('#chat-model', panel);
  if (!select) return;
  const thread = chatThreads.get(chatThreadKey(detail.chatId, detail.card.id));
  const note = $('#model-status', panel);
  const preference = detail.modelPreference || '';
  const busy = thread.pending || thread.restoringFiles || live?.state === 'running' || live?.state === 'waiting';
  const current = $('#model-current', panel);
  $('#model-default', panel).hidden = !panel.catalog || !!preference || !!detail.roleModel;
  if (detail.roleModel) {
    current.textContent = detail.roleModel;
    paintHTML(select, `<option>${esc(detail.roleModel)}</option>`);
    select.title = detail.roleModel;
  } else if (panel.catalog) {
    const groups = new Map();
    for (const option of panel.catalog.models) {
      const slash = option.name.indexOf('/');
      const provider = slash < 0 ? uiText("已配置模型") : option.name.slice(0, slash);
      const alias = slash < 0 ? option.name : option.name.slice(slash + 1);
      if (!groups.has(provider)) groups.set(provider, []);
      groups.get(provider).push(`<option value="${esc(option.name)}">${esc(alias === option.model ? alias : alias + ' · ' + option.model)}</option>`);
    }
    const options = [...groups].map(([provider, items]) => `<optgroup label="${esc(provider)}">${items.join('')}</optgroup>`).join('');
    const key = preference || panel.catalog.active;
    const selected = panel.catalog.models.find(option => option.name === key);
    const shortName = selected?.model || key.slice(key.indexOf('/') + 1);
    const defaultModel = panel.catalog.models.find(option => option.name === panel.catalog.active);
    const missing = preference && !selected;
    paintHTML(select, `<option value="">${uiText("跟随默认 ·")} ${esc(defaultModel?.model || panel.catalog.active)}</option>${options}${missing ? `<option disabled value="${esc(preference)}">${esc(preference)}${uiText("（已移除）")}</option>` : ''}`);
    select.value = preference;
    select.title = key;
    current.textContent = missing ? shortName + uiText("（已移除）") : shortName;
  } else {
    current.textContent = preference || (panel.modelError ? uiText("模型列表不可用") : uiText("读取模型…"));
    select.title = preference;
    paintHTML(select, `<option>${esc(current.textContent)}</option>`);
  }
  select.disabled = !!detail.roleModel || !panel.catalog || busy || !!thread.changingRole || !!thread.changingModel || !!thread.changingEffort;
  note.textContent = detail.roleModel ? uiText("由角色指定") : thread.changingModel ? uiText("正在切换模型…") : panel.modelError || '';
  note.classList.toggle('role-model-note',!!detail.roleModel);
  select.parentElement.title = busy ? uiText("本轮完成后可更换模型") : select.title || uiText("选择模型");
  updateEffortPicker(panel, detail, live);
  $('#chat-send', panel).disabled = !!(thread.pending || thread.restoringFiles || thread.changingRole || thread.changingModel || thread.changingEffort);
}

function mountModelPicker(panel, detail) {
  const {chatId, card} = detail;
  const thread = chatThreads.get(chatThreadKey(chatId, card.id));
  const select = $('#chat-model', panel);
  const effortSelect = $('#chat-effort', panel);
  const repaint = () => {
    if (state.detail?.chatId === chatId && state.detail?.card?.id === card.id) paintDetail(true);
  };
  historyAPI('/api/models').then(catalog => {
    panel.catalog = catalog;
    repaint();
  }).catch(err => {
    panel.modelError = err.status === 501 ? uiText("当前 NekoCode 版本不支持会话模型选择。") :
      err.status === 503 ? err.message : uiText("暂时无法读取模型列表。");
    repaint();
  });
  select.onchange = async () => {
    if (select.disabled || thread.changingModel || thread.changingEffort) return;
    const model = select.value;
    thread.changingModel = true;
    panel.modelError = '';
    panel.effortError = '';
    repaint();
    try {
      const response = await mutateCard('/api/sessions/' + encodeURIComponent(chatId) + '/model', 'PUT', {cardId:card.id, model});
      if (state.detail?.chatId === chatId && state.detail?.card?.id === card.id) {
        state.detail.modelPreference = response.modelPreference || '';
        state.detail.reasoningEffortPreference = response.reasoningEffortPreference || '';
        state.settingsRevision = (state.settingsRevision || 0) + 1;
      }
    } catch (err) {
      panel.modelError = err.message;
    } finally {
      thread.changingModel = false;
      repaint();
    }
  };
  if (effortSelect) {
    effortSelect.onchange = async () => {
      if (effortSelect.disabled || thread.changingModel || thread.changingEffort) return;
      const reasoningEffort = effortSelect.value;
      thread.changingEffort = true;
      panel.effortError = '';
      repaint();
      try {
        const response = await mutateCard('/api/sessions/' + encodeURIComponent(chatId) + '/model', 'PUT', {cardId:card.id, reasoningEffort});
        if (state.detail?.chatId === chatId && state.detail?.card?.id === card.id) {
          state.detail.modelPreference = response.modelPreference || '';
          state.detail.reasoningEffortPreference = response.reasoningEffortPreference || '';
          state.settingsRevision = (state.settingsRevision || 0) + 1;
        }
      } catch (err) {
        panel.effortError = err.message;
      } finally {
        thread.changingEffort = false;
        repaint();
      }
    };
  }
}

// Network chunks can split both a JSON line and a multi-byte character.
async function readChatReply(response, onPreview) {
  if (!response.headers?.get('content-type')?.includes('application/x-ndjson')) return response.json();
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let tail = '';
  try {
    for (;;) {
      const {done, value} = await reader.read();
      const lines = (tail + decoder.decode(value, {stream:!done})).split('\n');
      tail = done ? '' : lines.pop();
      for (const line of lines) {
        if (!line.trim()) continue;
        const frame = JSON.parse(line);
        if (frame.type === 'preview') onPreview(frame.edits);
        if (frame.type === 'result') return frame;
        if (frame.type === 'error') throw new Error(uiError(frame.error) || uiText("请求未完成"));
      }
      if (done) throw new Error(uiText("回复连接已中断，可在轮次明细中查看最终结果。"));
    }
  } finally {
    reader.cancel().catch(() => {});
    reader.releaseLock();
  }
}

function previewText(thread) {
  return thread.preview ? [...thread.preview.values()].filter(Boolean).join('\n\n') : '';
}

function atChatBottom(log) {
  return log.scrollHeight - log.scrollTop - log.clientHeight <= 4;
}

function paintChatPreview(log, thread, follow = atChatBottom(log)) {
  const body = $('#chat-preview-text', log);
  if (!body) return;
  const text = previewText(thread);
  // Append ordinary deltas to the same text node to preserve text selections.
  const node = body.firstChild;
  if (node && text.startsWith(node.data)) {
    if (node.length < text.length) node.appendData(text.slice(node.length));
  } else {
    body.textContent = text;
  }
  $('#chat-preview', log).hidden = !text;
  $('#chat-wait', log).textContent = text ? uiText("正在回复…") : uiText("等待回复…");
  if (follow) log.scrollTop = log.scrollHeight;
  log.onscroll();
}

function recordedUpload(input, files) {
  // Strip only the generated suffix that matches this turn's uploaded files.
  const lines = (input || '').trimEnd().split('\n');
  const markers = [];
  while (/^\[Image #\d+\](?:\s*\[Image #\d+\])*$/u.test(lines.at(-1))) {
    markers.unshift(...lines.pop().match(/\[Image #\d+\]/g));
    while (lines.at(-1) === '') lines.pop();
  }
  let imageCount = 0;
  const refs = lines.slice(-files.length);
  const images = new Set();
  const matched = refs.length === files.length && files.every((name,i) => {
    if (refs[i] === `图片 ${imageCount + 1}：${name}`) {
      imageCount++;
      images.add(i);
      return true;
    }
    if (refs[i].startsWith('文件："') && refs[i].endsWith('"')) {
      const parts = refs[i].slice(4, -1).split('/');
      return parts.length >= 2 && parts.at(-2).startsWith('attachments-') &&
        parts.at(-1) === String(i + 1).padStart(2, '0') + '-' + name;
    }
    return false;
  }) && (!markers.length || (markers.length === imageCount && markers.every((m,i) => m === `[Image #${i+1}]`)));
  const text = matched ? lines.slice(0,-files.length).join('\n').trimEnd() : input;
  return {text:text || '', images:matched ? images : new Set()};
}

function turnAttachmentURL(turnId, index) {
  return '/api/turns/' + encodeURIComponent(turnId) + '/attachments/' + index;
}

function uploadedMessageHTML(turnId, input, files) {
  if (!turnId || !files?.length) return esc(input);
  const {text,images} = recordedUpload(input,files);
  const items = files.map((name,i) => {
    const url = turnAttachmentURL(turnId,i);
    const image = images.has(i) || /\.(png|jpe?g|gif|webp)$/i.test(name);
    const preview = image ? ' data-image-preview' : '';
    return `<a download="${esc(name)}" href="${url}"${preview} aria-label="${uiText("下载 ·")} ${esc(name)}">${esc(name)}</a>`;
  });
  return esc(text) + '<div class="file-downloads">' + items.join('') + '</div>';
}

// Delegate to the links because both transcript views replace their rows.
let attachmentPreview;
function closeAttachmentPreview() {
  attachmentPreview?.image.remove();
  attachmentPreview = null;
}

function openAttachmentPreview(event) {
  const link = event.target.closest?.('a[data-image-preview]');
  if (!link || attachmentPreview?.link === link || event.pointerType === 'touch') return;
  closeAttachmentPreview();
  const image = document.createElement('img');
  image.className = 'attachment-preview';
  image.alt = '';
  image.hidden = true;
  attachmentPreview = {link, image};
  image.onerror = () => {
    if (attachmentPreview?.image === image) closeAttachmentPreview();
  };
  image.onload = () => {
    if (attachmentPreview?.image !== image) return;
    if (!link.isConnected) return closeAttachmentPreview();
    const rect = link.getBoundingClientRect();
    const below = innerHeight - rect.bottom;
    const above = rect.top;
    image.style.maxHeight = Math.max(0, Math.min(260, Math.max(above, below) - 8)) + 'px';
    image.hidden = false;
    image.style.left = Math.max(8, Math.min(rect.left, innerWidth - image.offsetWidth - 8)) + 'px';
    image.style.top = (below >= image.offsetHeight + 8 ? rect.bottom : rect.top - image.offsetHeight) + 'px';
  };
  document.body.appendChild(image);
  image.src = link.href + '?preview=1';
}

document.addEventListener('pointerover', openAttachmentPreview);
document.addEventListener('focusin', openAttachmentPreview);
function leaveAttachmentPreview(event) {
  if (!attachmentPreview) return;
  const {link, image} = attachmentPreview;
  if ((event.target === link || event.target === image) &&
      event.relatedTarget !== image && event.relatedTarget !== link) closeAttachmentPreview();
}
document.addEventListener('pointerout', leaveAttachmentPreview);
document.addEventListener('focusout', leaveAttachmentPreview);
document.addEventListener('keydown', event => {
  if (event.key === 'Escape') closeAttachmentPreview();
});
window.addEventListener('hashchange', closeAttachmentPreview);
window.addEventListener('resize', closeAttachmentPreview);
document.addEventListener('scroll', closeAttachmentPreview, true);

// A pruned recording may still have its index entry. Keep the copy received
// by this browser until the recording can supply the same messages.
function hasRecordedReply(history, turn) {
  const saved = history.get(turn.id);
  if (turn.stopReason === 'cancelled' && turn.assistantReply && !saved?.assistantReply) return false;
  return saved && (saved.userInput || !turn.userInput) &&
    (saved.assistantReply || saved.error || !turn.assistantReply) &&
    (saved.attachments?.length || !turn.attachments?.length);
}

const turnDate = new Intl.DateTimeFormat(uiLocale, {year:'numeric', month:'2-digit', day:'2-digit', hour:'2-digit', minute:'2-digit', hourCycle:'h23'});
const turnClock = new Intl.DateTimeFormat(uiLocale, {hour:'2-digit', minute:'2-digit', hourCycle:'h23'});

function chatTimeHTML(turn) {
  const stamp = turn.startedAt > 0 ? turn.startedAt : turn.finishedAt;
  const date = new Date(stamp);
  if (!(stamp > 0) || !Number.isFinite(date.getTime())) return '';
  const label = turn.startedAt > 0 ? uiText("开始时间") : uiText("结束时间");
  const full = turnDate.format(date);
  const display = date.toDateString() === new Date().toDateString() ? turnClock.format(date) : full;
  return `<time datetime="${date.toISOString()}" title="${label} ${full}" aria-label="${label} ${full}">${display}</time>`;
}

function chatTurnHTML(turn, pending, canRetry = false) {
  const retry = canRetry ? `<button type="button" class="chat-retry" aria-label="${uiText("重试此消息")}">
    <svg viewBox="0 0 16 16" aria-hidden="true"><path d="M2.5 7a5.6 5.6 0 1 1 1.2 4.6M2.5 3v4h4"/></svg>${uiText("重试")}</button>` : '';
  const question = uploadedMessageHTML(turn.id, turn.userInput, turn.attachments) +
    (turn.attachments?.length ? '' : (turn.picked || []).map(name => `<div>${uiText("附件：")}${esc(name)}</div>`).join(''));
  const round = turn.number > 0 ? `<a class="chat-round" href="#/turn/${encodeURIComponent(turn.id)}" aria-label="${uiText("查看第 {n} 轮详情",{n:turn.number})}">${uiText("第 {n} 轮",{n:turn.number})}</a>` : '';
  const meta = [question ? `<span class="chat-author">${uiText("用户")}</span>` : '', chatTimeHTML(turn), round].filter(Boolean);
  const heading = meta.length ? `<div class="chat-meta">${meta.join('')}</div>` : '';
  const user = question ? `<div class="turnmsg user"><span class="chat-mark" aria-hidden="true">›</span><div class="turnmsg-v">${question}</div></div>` : '';
  const response = (role, body, kind = 'assistant', action = '') => {
    const label = question && role === 'NekoCode' ? 'visually-hidden' : 'chat-role';
    return `<div class="turnmsg ${kind}"><span class="chat-mark" aria-hidden="true" title="${role}">${kind === 'error' ? '!' : '•'}</span>
      <div class="chat-response"><span class="${label}">${role}${action}</span>${body}</div></div>`;
  };
  const reply = turn.assistantReply || turn.error;
  const stopped = turn.stopReason === 'cancelled';
  if (stopped) {
    const body = turn.assistantReply ? `<div class="turnmsg-v md">${renderMarkdown(turn.assistantReply)}</div>` : '';
    return heading + user + response(uiText("已停止"), body, 'assistant', retry);
  }
  const answer = reply || (turn.isError && !turn.requestError) ? response(turn.isError ? uiText("执行失败") : 'NekoCode', `<div class="turnmsg-v md">${renderMarkdown(reply || '')}</div>`, turn.isError ? 'error' : 'assistant', turn.requestError ? '' : retry) : '';
  const failure = (turn.partial ? response(uiText("部分回复"), `<div class="turnmsg-v">${esc(turn.partial)}</div>`) : '') +
    (turn.requestError ? response(uiText("请求未完成"), `<div class="turnmsg-v">${esc(turn.requestError)}</div>`, 'error', retry) : '');
  const preview = pending ? response('NekoCode', `<div id="chat-preview" aria-live="off" hidden><div class="turnmsg-v" id="chat-preview-text"></div></div><div id="chat-wait" role="status">${uiText("等待回复…")}</div>`) : '';
  return heading + (user + answer + failure + preview || `<p class="chat-log-status">${uiText("本轮没有录制对话内容。")}</p>`);
}

function paintChatMessages(button, log, thread, initial = false) {
  if (button) button.disabled = thread.pending || !!thread.restoringFiles || !!thread.changingRole || !!thread.changingModel;
  const follow = initial || atChatBottom(log);
  const top = log.scrollTop;
  const edge = log.getBoundingClientRect().top;
  const anchor = !follow && Array.from(log.children).find(el => el.dataset.turnKey && el.getBoundingClientRect().bottom > edge);
  const anchorOffset = anchor && anchor.getBoundingClientRect().top;
  // Keep turn elements mounted. Prepending a page or streaming a reply must
  // not destroy a selection in an older message.
  const existing = new Map(Array.from(log.children, el => [el.dataset.turnKey, el]));
  const local = new Set(thread.local);
  const optimistic = new Set(thread.local.map(t => t.id).filter(Boolean));
  const turns = [...thread.history.values()].filter(turn => !optimistic.has(turn.id)).concat(thread.local)
    .sort((a,b) => a.finishedAt - b.finishedAt || (a.sequence ?? Number.MAX_SAFE_INTEGER) - (b.sequence ?? Number.MAX_SAFE_INTEGER));
  const placeholder = thread.notice || !turns.length;
  const keys = new Set(turns.map(turn => turn.localKey || 'turn:' + turn.id));
  if (placeholder) keys.add('notice');
  for (const [key, el] of existing) if (!keys.has(key)) el.remove();
  let cursor = log.firstElementChild;
  function place(key, className, html) {
    let el = existing.get(key);
    if (!el) {
      el = document.createElement('div');
      el.dataset.turnKey = key;
      el.className = className;
    }
    if (el !== cursor) log.insertBefore(el, cursor);
    cursor = el.nextElementSibling;
    if (html !== undefined) paintHTML(el, html);
    return el;
  }
  if (placeholder) place('notice', 'chat-log-status', esc(thread.notice || uiText("暂无对话记录。")));
  for (const turn of turns) {
    const sequence = turn.sequence || thread.history.get(turn.id)?.sequence;
    if (sequence) thread.latestRendered = Math.max(thread.latestRendered || 0, sequence);
    const el = place(turn.localKey || 'turn:' + turn.id, 'chat-turn');
    const canRetry = button && (turn.isError || turn.requestError) &&
      (thread.retryInputs?.has(turn.id || turn.localKey) || (turn.id && turn.userInput && turn.attachments?.length) || (turn.userInput && !turn.attachments?.length && !turn.picked?.length));
    if (el.renderedTurn !== turn || local.has(turn)) {
      paintHTML(el, chatTurnHTML(turn, thread.pending && turn === thread.local.at(-1), canRetry));
      el.renderedTurn = turn;
    }
    if (canRetry) {
      const retry = el.querySelector('.chat-retry');
      if (retry) {
        retry.disabled = button.disabled;
        retry.onclick = () => thread.retry(turn);
      }
    }
  }
  if (thread.pending) paintChatPreview(log, thread, false);
  if (follow) log.scrollTop = log.scrollHeight;
  else if (anchor && anchor.isConnected) log.scrollTop += anchor.getBoundingClientRect().top - anchorOffset;
  else log.scrollTop = top;
  log.onscroll();
}

// Scroll positions survive the full innerHTML repaint that every live
// snapshot triggers; otherwise a scrolled-down feed jumps back to the top.
// Keyed by chat so switching sessions does not restore another one's offset.
const scrollMemory = new Map();
const scrollKey = (el) => (state.detailChat || '') + ':' + el.dataset.scroll;

// Only the most recent chat's offsets are worth keeping.
function pruneScrollMemory() {
  const prefix = (state.detailChat || '') + ':';
  for (const key of scrollMemory.keys()) {
    if (!key.startsWith(prefix)) scrollMemory.delete(key);
  }
}

function rememberScroll() {
  for (const el of document.querySelectorAll('[data-scroll]')) {
    scrollMemory.set(scrollKey(el), el.scrollTop);
  }
}

function restoreScroll() {
  for (const el of document.querySelectorAll('[data-scroll]')) {
    const saved = scrollMemory.get(scrollKey(el));
    if (saved != null) el.scrollTop = saved;
  }
}

function tickTurnClock(cur) {
  const el = document.querySelector('[data-elapsed]');
  if (!el || !cur) return;
  clearInterval(tickTurnClock.timer);
  // Both the header pill and the turn strip show the elapsed time; update
  // every node carrying the marker.
  tickTurnClock.timer = setInterval(() => {
    const nodes = document.querySelectorAll('[data-elapsed]');
    if (!nodes.length) { clearInterval(tickTurnClock.timer); return; }
    const text = fmtDuration(Date.now() - new Date(cur.startedAt).getTime());
    for (const node of nodes) node.textContent = text;
  }, 1000);
}

function contextHTML(ctx) {
  const segs = (ctx.segments || []).filter((s) => s.key !== 'free' && s.tokens > 0);
  const stack = segs.map((s) => `<i style="width:${Math.max(0.5, s.percent)}%;background:${toneColor[s.tone] || 'var(--teal)'}" title="${esc(s.label)}"></i>`).join('');
  const rows = (ctx.segments || []).map((s) => `<div class="seg">
      <em style="background:${toneColor[s.tone] || 'var(--teal)'};${s.key === 'free' ? 'border:1px solid var(--line)' : ''}"></em>
      <span>${esc(s.label)}</span>
      <span class="n">${fmtTokens(s.tokens)}</span>
      <span class="p">${(s.percent || 0).toFixed(1)}%</span>
    </div>`).join('');
  const cachePct = Math.round((ctx.cacheHitRatio || 0) * 100);
  return `<div class="stack">${stack}</div>
    <div class="seglist">${rows}</div>
    <div class="gauge" style="margin-top:14px;padding-top:12px;border-top:1px solid var(--line-soft)">
      <div class="g"><span>${uiText("上下文")}</span><div class="t"><i style="width:${Math.min(100, Math.round((ctx.percentUsed || 0) * 100))}%;background:var(--teal)"></i></div><span class="v">${Math.round((ctx.percentUsed || 0) * 100)}%</span></div>
      <div class="g"><span>${uiText("缓存命中")}</span><div class="t"><i style="width:${cachePct}%;background:var(--gold)"></i></div><span class="v">${cachePct}%</span></div>
      <div class="g"><span>${uiText("消息")}</span><div class="t"><i style="width:100%;background:var(--blue);opacity:.35"></i></div><span class="v">${ctx.messageCount ?? 0}</span></div>
      <div class="g"><span>${uiText("压缩")}</span><div class="t"><i style="width:100%;background:var(--violet);opacity:.35"></i></div><span class="v">${ctx.compactCount ?? 0}×</span></div>
    </div>`;
}

function feedHTML(live, turns) {
  const cur = live?.current;
  const running = !!cur || live?.state === 'running' || live?.state === 'waiting';
  const last = live?.last;
  const stored = turns[0];
  const latest = !last || (stored && Date.parse(stored.finishedAt) > Date.parse(last.finishedAt)) ? stored : last;
  const acts = (running ? cur?.activities : latest?.activities) || [];
  if (!acts.length) {
    // A turn without tool calls has nothing to list. The phase it ran in is
    // shown in the header, so say what happened instead of implying a gap.
    const phase = cur?.phase || '';
    const hint = running
      ? (phase ? `${uiText("正在")} <b>${esc(phase)}</b>${uiText("，尚未调用工具。")}` : uiText("等待运行事件…"))
      : uiText("最近一轮没有记录工具活动。");
    return `<div class="empty" style="padding:26px">${hint}</div>`;
  }
  const icons = { tool: '⌕', thinking: '✳', phase: '◈', error: '!', subagent: '❖', notice: '·' };
  const rows = acts.slice().reverse().map((a) => {
    const isTool = a.kind === 'tool' || a.kind === 'error';
    const detail = a.detail ? ` <span class="faint mono">· ${esc(a.detail)}</span>` : '';
    const body = isTool
      ? `${uiText("工具")} <code>${esc(a.name || '?')}</code>${detail}`
      : a.kind === 'phase' ? `${uiText("阶段")} <b>${esc(a.name)}</b>`
      : a.kind === 'thinking' ? `${uiText("推理")} <span class="faint">· ${esc(a.detail || '')}</span>`
      : `<b>${esc(a.name || a.kind)}</b> ${esc(a.detail || '')}`;
    return `<div class="ev ${esc(a.kind)}">
      <span class="t">${ts(a.at)}</span>
      <span class="i">${icons[a.kind] || '·'}</span>
      <span class="m">${body}${a.isError ? ` <span class="faint">${uiText("· 失败")}</span>` : ''}</span>
      <span class="d">${a.inProgress ? uiText("执行中") : a.durationMs == null ? '—' : fmtMs(a.durationMs)}</span>
    </div>`;
  }).join('');
  return `<div class="feed" data-scroll="feed">${rows}</div>`;
}

// stopPill renders the terminal state badge for one turn.
function stopPill(t) {
  return t.isError
    ? `<span class="pill bad" title="${esc(t.stopReason || 'error')}">${esc(({cancelled:uiText("已取消"),error:uiText("执行失败"),error_during_execution:uiText("执行失败")})[t.stopReason] || uiText("执行失败"))}</span>`
      + (t.failureHandled ? ` <span class="pill">${uiText("已处理")}</span>` : '')
    : `<span class="pill ok" title="${esc(t.stopReason || 'success')}">${esc(({success:uiText("已完成"),completed:uiText("已完成"),cancelled:uiText("已取消"),max_steps:uiText("达到步数上限")})[t.stopReason] || t.stopReason || uiText("已完成"))}</span>`;
}

function handlingButton(turn) {
  return turn.isError ? `<button type="button" class="card-action" data-handle-turn="${esc(turn.id)}" data-handled="${!!turn.failureHandled}">${turn.failureHandled ? uiText("恢复待处理") : uiText("标记已处理")}</button>` : '';
}

function bindHandlingButtons(app) {
  const origin = location.hash;
  for (const button of app.querySelectorAll('[data-handle-turn]')) {
    button.onclick = async event => {
      event.stopPropagation();
      button.disabled = true;
      try {
        await mutateCard('/api/turns/' + encodeURIComponent(button.dataset.handleTurn) + '/handling','PUT',{handled:button.dataset.handled !== 'true'});
        if (location.hash === origin) await route();
      } catch (err) {
        if (location.hash === origin) window.alert(err.message);
      } finally { button.disabled = false; }
    };
  }
}

// turnCells renders the cells every turn table shares. Column variants that
// differ between views (session link, context column) are added by callers.
function turnCells(t, whenFmt) {
  const tool = `${t.toolCalls ?? 0} / ${t.toolErrors ? `<span style="color:var(--red)">${t.toolErrors}✗</span>` : 0}`;
  return `<td class="mono"><a href="#/turn/${encodeURIComponent(t.id)}">${whenFmt(t.finishedAt)}</a></td>
    <td class="num">${fmtMs(t.durationMs)}</td>
    <td class="num">${t.stepCount ?? 0}</td>
    <td class="num">${tool}</td>
    <td class="num">${fmtTokens(t.usage?.turnInput)}</td>
    <td class="num" style="color:var(--teal)">${fmtTokens(t.usage?.turnCached)}</td>
    <td class="num" style="color:var(--blue)">${fmtTokens(t.usage?.turnOutput)}</td>
    <td class="num faint">${t.usage?.contextTokens == null ? '—' : fmtTokens(t.usage.contextTokens)}</td>`;
}

// turnsTable lists recent turns inside a fixed-height scroller so a long
// history does not stretch the whole page. The scroll position survives the
// per-snapshot repaint through data-scroll.
function turnsTable(turns, whenFmt = ts, canHandle = false) {
  if (!turns.length) return `<div class="empty">${uiText("还没有完成的轮次。")}</div>`;
  const rows = turns.map((t) => `<tr class="clickable" data-turn="${esc(t.id)}">${turnCells(t, whenFmt)}<td>${stopPill(t)} ${canHandle ? handlingButton(t) : ''}</td></tr>`).join('');
  return `<div class="tablescroll" data-scroll="turns"><table>
    <thead><tr><th>${uiText("时间")}</th><th class="r">${uiText("耗时")}</th><th class="r">${uiText("步数")}</th><th class="r">${uiText("工具")}</th>
      <th class="r">${uiText("输入")}</th><th class="r">${uiText("缓存")}</th><th class="r">${uiText("输出")}</th><th class="r">${uiText("上下文")}</th><th>${uiText("状态")}</th></tr></thead>
    <tbody>${rows}</tbody></table></div>`;
}

// turnStrip renders the in-flight (or most recent) turn as a single line above
// the turn list. It carries only the headline numbers: the table below already
// lists every per-turn field, so repeating them here just forces a wrap.
// Token usage only settles with the result frame, so an in-flight turn says so
// instead of showing zeros.
function turnStrip(kind, cur, last) {
  const cell = (k, v) => `<span class="cell"><span class="k">${k}</span> <span class="v">${esc(v)}</span></span>`;
  if (kind === 'cur' && cur) {
    const elapsed = fmtDuration(Date.now() - new Date(cur.startedAt).getTime());
    return `<div class="turnstrip">
      <span class="state">${uiText("● 运行中")}</span>
      <span class="cell"><span class="k">${uiText("已用")}</span> <span class="v" data-elapsed>${elapsed}</span></span>
      ${cell(uiText("阶段"), cur.phase || '—')}
      ${cell(uiText("工具"), `${cur.toolCalls ?? 0} ${uiText("次")}`)}
      <span class="sep"></span>
      <span class="k mono">${uiText("token 完成后结算")}</span>
    </div>`;
  }
  if (!last) {
    return `<div class="turnstrip"><span class="k">${uiText("还没有完成的轮次。")}</span></div>`;
  }
  const failed = last.isError;
  const total = (last.usage?.turnInput || 0) + (last.usage?.turnOutput || 0);
  return `<div class="turnstrip">
    <span class="state ${failed ? 'err' : ''}">${failed ? uiText("✕ 最近一轮失败") : uiText("✓ 最近一轮")}</span>
    ${cell(uiText("耗时"), fmtMs(last.durationMs))}
    ${cell(uiText("工具"), `${last.toolCalls ?? 0} ${uiText("次")}${last.toolErrors ? ` / ${last.toolErrors} ${uiText("失败")}` : ''}`)}
    ${cell('token', fmtTokens(total))}
    ${cell(uiText("缓存命中"), hit(last))}
    <span class="sep"></span>
    ${cell(uiText("结束"), ts(last.finishedAt))}
  </div>`;
}

function hit(t) {
  const c = t.usage?.turnCached || 0, n = t.usage?.turnNew || 0;
  return c + n ? ((c / (c + n)) * 100).toFixed(0) + '%' : '—';
}

/* ---------- turns ---------- */
// renderTurn shows one turn as its own page: the conversation that produced it,
// the execution trace, and the token/time accounting. It reads the recorded
// event stream through the API, so a turn recorded by an older process still
// shows its content as long as the file is there.
async function renderTurn(id) {
  const app = $('#app');
  const target = location.hash;
  const back = `<a href="#/turns" class="backlink">${uiText("← 轮次")}</a>`;
  app.innerHTML = pageHeading(uiText("轮次详情"), back) + `<div class="panel empty">${uiText("加载中…")}</div>`;

  let data;
  try { data = await api('/api/turns/' + encodeURIComponent(id)); }
  catch (e) {
    if (location.hash === target) app.innerHTML = pageError(uiText("轮次详情"), e, back);
    return;
  }
  if (location.hash !== target) return;
  const t = data.turn;
  const acts = t.activities || [];
  const usage = t.usage || {};
  const total = (usage.turnInput ?? 0) + (usage.turnOutput ?? 0);

  const links = `<div class="page-actions">${back}<a href="#/session/${encodeURIComponent(t.chatId)}" class="backlink">${uiText("所属会话 →")}</a></div>`;
  app.innerHTML = `${pageHeading(uiText("轮次详情"), links)}

    <div class="panel turnsummary">
      <div class="turnsummary-main">
        <span class="mono turnrun">${esc(t.runId || t.id)}</span>
        ${stopPill(t)} ${data.canHandleFailures ? handlingButton(t) : ''}
        <span class="faint mono turnwhen">${dt(t.startedAt)} → ${dt(t.finishedAt)} · ${fmtMs(t.durationMs)}</span>
      </div>
      <div class="turnsplit">
        <div class="turnstat"><span class="label">${uiText("步数")}</span><span class="v mono">${t.stepCount ?? 0}</span></div>
        <div class="turnstat"><span class="label">${uiText("工具")}</span><span class="v mono">${t.toolCalls ?? 0}${t.toolErrors ? ` <span class="err">${t.toolErrors}✗</span>` : ''}</span></div>
        <div class="turnstat"><span class="label">${uiText("输入")}</span><span class="v mono">${fmtTokens(usage.turnInput)}</span></div>
        <div class="turnstat"><span class="label">${uiText("缓存")}</span><span class="v mono teal">${fmtTokens(usage.turnCached)}</span></div>
        <div class="turnstat"><span class="label">${uiText("输出")}</span><span class="v mono blue">${fmtTokens(usage.turnOutput)}</span></div>
        <div class="turnstat"><span class="label">${uiText("合计")}</span><span class="v mono">${fmtTokens(total)}</span></div>
        <div class="turnstat"><span class="label">${uiText("上下文")}</span><span class="v mono">${fmtTokens(usage.contextTokens)}</span></div>
        ${t.model ? `<div class="turnstat"><span class="label">${uiText("模型")}</span><span class="v mono">${esc(t.model)}</span></div>` : ''}
      </div>
      ${t.isError && t.error ? `<div class="turnerr"><span class="pill bad">${uiText("错误")}</span><span class="mono">${esc(t.error)}</span></div>` : ''}
    </div>

    <div class="panel turnpanel">
      <div class="panel-h"><h3>${uiText("对话")}</h3></div>
      <div class="turnbody">
        ${data.userInput || data.attachments?.length ? `<div class="turnmsg"><div class="turnmsg-k">${uiText("用户")}</div><div class="turnmsg-v">${uploadedMessageHTML(t.id,data.userInput,data.attachments)}</div></div>` : ''}
        ${data.assistantReply ? `<div class="turnmsg"><div class="turnmsg-k">${uiText("回复")}</div><div class="turnmsg-v md">${renderMarkdown(data.assistantReply)}</div></div>` : ''}
        ${(!data.userInput && !data.assistantReply && !data.attachments?.length) ? `<div class="empty">${uiText("该轮次没有录制消息内容（早期数据，或录制文件已被清理）。")}</div>` : ''}
      </div>
    </div>

    <div class="panel turnpanel">
      <div class="panel-h"><h3>${uiText("执行流水")}</h3><span class="faint mono" style="font-size:12px">${acts.length} ${uiText("条 · 最新在前")}</span></div>
      ${acts.length ? `<div class="evlist">${acts.map(activityRow).join('')}</div>` : `<div class="empty">${uiText("没有记录工具活动。")}</div>`}
    </div>`;
  bindHandlingButtons(app);
}

// bindTurnRows makes every turn row open that turn's page. Call it after any
// render that produced tr[data-turn]; the bound flag keeps a repaint from
// stacking a second listener on a row that survived the update.
function bindTurnRows(root) {
  (root || document).querySelectorAll('tr[data-turn]').forEach((tr) => {
    if (tr.dataset.bound) return;
    tr.dataset.bound = '1';
    tr.addEventListener('click', () => {
      location.hash = '#/turn/' + encodeURIComponent(tr.dataset.turn);
    });
  });
}


// renderMarkdown turns an assistant reply into HTML. The input is escaped
// first and only a small set of constructs is recognised afterwards, so no
// model-produced text can inject markup: the only tags that reach the page are
// the ones this function writes.
//
// The supported subset is what replies actually use — fenced code, inline
// code, bold, headings, lists, tables and blockquotes — measured over the
// recorded transcripts rather than assumed.
function renderMarkdown(src) {
  const text = String(src ?? '').replace(/\r\n?/g, '\n');
  const lines = text.split('\n');
  const out = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];

    // Fenced code block: everything until the closing fence is literal.
    const fence = line.match(/^\s*```(\w*)\s*$/);
    if (fence) {
      const lang = fence[1];
      const body = [];
      i++;
      while (i < lines.length && !/^\s*```\s*$/.test(lines[i])) {
        body.push(lines[i]);
        i++;
      }
      i++; // closing fence
      out.push(`<pre class="md-code"${lang ? ` data-lang="${esc(lang)}"` : ''}><code>${esc(body.join('\n'))}</code></pre>`);
      continue;
    }

    // Table: a header row followed by a separator row.
    if (/^\s*\|/.test(line) && i + 1 < lines.length && /^\s*\|[\s:|-]+\|\s*$/.test(lines[i + 1])) {
      const cells = (l) => l.trim().replace(/^\||\|$/g, '').split('|').map((c) => c.trim());
      const head = cells(line);
      i += 2;
      const rows = [];
      while (i < lines.length && /^\s*\|/.test(lines[i])) {
        rows.push(cells(lines[i]));
        i++;
      }
      out.push(`<table class="md-table"><thead><tr>${head.map((c) => `<th>${inline(c)}</th>`).join('')}</tr></thead>`
        + `<tbody>${rows.map((r) => `<tr>${r.map((c) => `<td>${inline(c)}</td>`).join('')}</tr>`).join('')}</tbody></table>`);
      continue;
    }

    const heading = line.match(/^(#{1,6})\s+(.*)$/);
    if (heading) {
      const level = Math.min(6, heading[1].length + 2); // page already has h1-h3
      out.push(`<h${level} class="md-h">${inline(heading[2])}</h${level}>`);
      i++;
      continue;
    }

    // Lists: consecutive items of the same kind become one list.
    if (/^\s*([-*+]|\d+\.)\s+/.test(line)) {
      const ordered = /^\s*\d+\./.test(line);
      const items = [];
      while (i < lines.length && /^\s*([-*+]|\d+\.)\s+/.test(lines[i])) {
        items.push(lines[i].replace(/^\s*([-*+]|\d+\.)\s+/, ''));
        i++;
      }
      const tag = ordered ? 'ol' : 'ul';
      out.push(`<${tag} class="md-list">${items.map((it) => `<li>${inline(it)}</li>`).join('')}</${tag}>`);
      continue;
    }

    if (/^\s*>\s?/.test(line)) {
      const quote = [];
      while (i < lines.length && /^\s*>\s?/.test(lines[i])) {
        quote.push(lines[i].replace(/^\s*>\s?/, ''));
        i++;
      }
      out.push(`<blockquote class="md-quote">${inline(quote.join(' '))}</blockquote>`);
      continue;
    }

    if (line.trim() === '') { i++; continue; }

    // Paragraph: consecutive non-blank lines join with a line break.
    const para = [];
    while (i < lines.length && lines[i].trim() !== ''
      && !/^\s*```/.test(lines[i]) && !/^\s*#/.test(lines[i])
      && !/^\s*([-*+]|\d+\.)\s+/.test(lines[i]) && !/^\s*>/.test(lines[i])
      && !/^\s*\|/.test(lines[i])) {
      para.push(lines[i]);
      i++;
    }
    if (para.length === 0) para.push(lines[i++]);
    out.push(`<p class="md-p">${para.map(inline).join('<br>')}</p>`);
  }

  return out.join('');

  // inline handles the constructs that live inside one line. The text is
  // already going through esc() at each substitution point.
  function inline(t) {
    return esc(t)
      .replace(/`([^`]+)`/g, '<code class="md-inline">$1</code>')
      .replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>')
      .replace(/(^|[^*])\*([^*\s][^*]*)\*/g, '$1<em>$2</em>');
  }
}

// activityRow renders one trace entry. The grid is four columns defined by
// .evrow: time, kind, what ran, how long. Detail stays in the third column and
// truncates, with the full text in the title so nothing is lost.
function activityRow(a) {
  const kind = a.isError ? 'bad' : (a.kind === 'tool' ? 'ok' : '');
  const label = a.kind === 'tool' ? (a.name || 'tool') : (a.kind || 'event');
  const detail = a.detail ? `<span class="faint"> ${esc(a.detail)}</span>` : '';
  // The arguments wrap instead of truncating: they are the payload of the row,
  // and a cut-off command line tells the reader nothing.
  return `<div class="evrow">
      <span class="k">${ts(a.at)}</span>
      <span><span class="pill ${kind}">${esc(a.kind || '—')}</span></span>
      <span class="c">${esc(label)}${detail}</span>
      <span class="d">${a.inProgress ? uiText("执行中") : a.durationMs == null ? '—' : fmtMs(a.durationMs)}</span>
    </div>`;
}

async function renderTurnHistory(filter, page) {
  const app = $('#app'), target = location.hash, size = turnPageSize();
  page = Number.isSafeInteger(page) && page > 0 ? page : 1;
  const byChat = filter.chatId !== undefined;
  const key = encodeURIComponent(filter.chatId || '');
  const base = byChat ? '#/turns/'+key : (filter.pending ? '#/pending-failures/' : '#/failed-turns/')+filter.from+'/'+filter.to;
  const title = byChat ? uiText("轮次明细") : filter.pending ? uiText("待处理的失败轮次") : uiText("失败轮次");
  const back = byChat ? `<a class="backlink" href="#/session/${key}">${uiText("返回会话")}</a>` : `<a class="backlink" href="#/overview">${uiText("返回概览")}</a>`;
  if (!byChat && ![filter.from,filter.to].every(n => /^\d+$/.test(n))) {
    app.innerHTML = pageError(title,new Error(uiText("时间范围无效")),back); return;
  }
  const query = byChat ? 'chatId='+key : (filter.pending ? 'pendingFailures=1' : 'failed=1')+'&from='+filter.from+'&to='+filter.to;
  let data;
  try { data = await api(`/api/turns?${query}&limit=${size}&offset=${(page-1)*size}`); }
  catch (e) { if (location.hash === target) app.innerHTML = pageError(title,e,back); return; }
  if (location.hash !== target) return;
  const pages = Math.max(1, Math.ceil(data.total / size));
  if (page > pages) { location.hash = base+'/'+pages; return; }
  const period = byChat ? '' : `<p class="page-note">${dt(Number(filter.from))} — ${dt(Number(filter.to))}</p>`;
  app.innerHTML = pageHeading(title,back,data.total) + period +
    `<section class="panel">${filter.pending && !data.total ? `<div class="empty">${uiText("所选时段没有待处理的失败轮次。")}</div>` : turnsTable(data.turns || [],byChat ? ts : dt, data.canHandleFailures)}<nav class="history-pages" aria-label="${uiText("历史轮次分页")}">
      ${page > 1 ? `<a href="${base}/${page-1}">${uiText("上一页")}</a>` : ''}
      <span>${page} / ${pages}</span>${page < pages ? `<a href="${base}/${page+1}">${uiText("下一页")}</a>` : ''}
    </nav></section>`;
  bindHandlingButtons(app);
  bindTurnRows(app);
}

async function renderTurns() {
  const app = $('#app');
  const target = location.hash;
  let data;
  try { data = await api('/api/turns?hours=168&limit=100'); } catch (e) {
    if (location.hash === target) app.innerHTML = pageError(uiText("轮次"), e);
    return;
  }
  if (location.hash !== target) return;
  const turns = data.turns || [];
  app.innerHTML = `${pageHeading(uiText("轮次"), `<span class="page-note">${uiText("近 7 天 · 最多显示 100 条")}</span>`, data.total ?? turns.length)}
    <div class="panel table-overflow" tabindex="0" aria-label="${uiText("轮次列表，可横向滚动")}">${turns.length ? `<table>
      <thead><tr><th>${uiText("结束")}</th><th>${uiText("会话")}</th><th class="r">${uiText("耗时")}</th><th class="r">${uiText("步数")}</th><th class="r">${uiText("工具")}</th>
        <th class="r">${uiText("输入")}</th><th class="r">${uiText("缓存")}</th><th class="r">${uiText("输出")}</th><th>${uiText("状态")}</th></tr></thead>
      <tbody>${turns.map((t) => `<tr class="clickable" data-turn="${esc(t.id)}">
        <td class="mono">${dt(t.finishedAt)}</td>
        <td class="mono">${esc(t.chatId)}</td>
        <td class="num">${fmtMs(t.durationMs)}</td>
        <td class="num">${t.stepCount ?? 0}</td>
        <td class="num">${t.toolCalls ?? 0} / ${t.toolErrors ? `<span style="color:var(--red)">${t.toolErrors}✗</span>` : 0}</td>
        <td class="num">${fmtTokens(t.usage?.turnInput)}</td>
        <td class="num" style="color:var(--teal)">${fmtTokens(t.usage?.turnCached)}</td>
        <td class="num" style="color:var(--blue)">${fmtTokens(t.usage?.turnOutput)}</td>
        <td>${stopPill(t)}</td>
      </tr>`).join('')}</tbody></table>` : `<div class="empty">${uiText("还没有轮次记录。")}</div>`}</div>`;

  // A row opens its own page: the turn's conversation and execution trace need
  // the whole width, and folding them into the list would push the table around.
  // One click, one destination: the whole row opens the turn's page. A link
  // inside the row would compete with the row for the same click, and which
  // page you got would depend on where exactly you hit — jump to the session
  // from the turn page instead, which links there explicitly.
  bindTurnRows(app);
}

/* ---------- events ---------- */
// Event kinds carry machine names; the log shows a label and a tone so the
// difference between a normal exit and a failure is visible at a glance.
const EVENT_KINDS = {
  session_started: { label: uiText("进程启动"), tone: 'ok' },
  session_start_failed: { label: uiText("启动失败"), tone: 'bad' },
  session_resume_failed: { label: uiText("恢复失败"), tone: 'bad' },
  session_detached: { label: uiText("解除会话绑定"), tone: 'idle' },
  session_reaped: { label: uiText("空闲回收"), tone: 'idle' },
  session_exited: { label: uiText("进程退出"), tone: '' },
};

async function renderEvents() {
  const app = $('#app');
  const target = location.hash;
  let data;
  try { data = await api('/api/events?limit=500'); } catch (e) {
    if (location.hash === target) app.innerHTML = pageError(uiText("事件"), e);
    return;
  }
  if (location.hash !== target) return;
  const events = data.events || [];
  const rows = events.map((e) => {
    const meta = EVENT_KINDS[e.kind] || { label: e.kind, tone: '' };
    return `<div class="evrow">
        <span class="k">${dt(e.at)}</span>
        <span class="pill ${meta.tone}">${esc(meta.label)}</span>
        <span class="c">${esc(e.chatId || '—')}</span>
        <span class="d" title="${esc(e.detail)}">${esc(e.detail || '')}</span>
      </div>`;
  }).join('');
  app.innerHTML = `${pageHeading(uiText("事件"), `<span class="page-note">${uiText("最近 500 条生命周期事件 · 最新在前")}</span>`, events.length)}
    ${events.length ? `<div class="evlist events-list">${rows}</div>` : `<div class="panel empty">${uiText("还没有事件。")}</div>`}`;
}

/* ---------- boot ---------- */
document.addEventListener('DOMContentLoaded', () => {
  initLanguageSwitch(() => Array.from(chatThreads.values()).some(thread => thread.draft || thread.files?.length) || document.querySelector('#result-note')?.value);
  connectStream();
  route();
  setInterval(() => {
    const tab = (location.hash || '#/overview').split('/')[1] || 'overview';
    if (['overview','sessions','sources','turns','events'].includes(tab)) route();
  }, 15000);
});
