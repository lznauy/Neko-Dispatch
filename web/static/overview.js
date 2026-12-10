// The header timeline owns the statistics range. Brushing pins an absolute
// interval; the initial week rolls forward with the server clock.
const overviewDay = 86400000;
const timelineSpan = 30 * overviewDay;
const overviewMetrics = [
  {id:'tasks', label:uiText("有活动的任务"), value:o => o.tasks?.length ?? 0, detail:o => uiText("{count} 个已结束轮次",{count:o.turns ?? 0}), breakdown:true},
  {id:'total', label:uiText("Token 总用量"), value:o => usageNumber.format(o.tokens?.total ?? ((o.tokens?.input || 0)+(o.tokens?.output || 0))), detail:o => `${uiText("输入")} ${usageNumber.format(o.tokens?.input || 0)} ${uiText("· 输出")} ${usageNumber.format(o.tokens?.output || 0)}`, breakdown:true},
  {id:'slowest', label:uiText("最慢轮次"), value:o => o.slowest ? durationLabel(o.slowest.durationMs) : '—', detail:o => o.slowest ? uiText("查看执行流水 →") : uiText("所选时段暂无轮次"), href:o => o.slowest && '#/turn/'+encodeURIComponent(o.slowest.id)},
  {id:'cache', label:uiText("缓存命中率"), value:o => (o.tokens?.cached || o.tokens?.new) ? pct(o.cacheHitRate) : '—', detail:o => `${uiText("已报告缓存命中")} `+fmtTokens(o.tokens?.cached)+' token'},
  {id:'duration', label:uiText("轮次耗时 P95"), value:o => o.turns ? durationLabel(o.p95Ms) : '—', detail:o => `${uiText("中位数")} `+(o.turns ? durationLabel(o.p50Ms) : '—')+' · '+(o.turns ?? 0)+` ${uiText("轮")}`},
  {id:'toolErrors', label:uiText("工具出错次数"), value:o => o.toolErrors ?? 0, detail:o => uiText("共调用 {count} 次",{count:o.toolCalls ?? 0})},
  {id:'input', label:uiText("输入 token"), value:o => fmtTokens(o.tokens?.input), detail:o => `${uiText("缓存")} `+fmtTokens(o.tokens?.cached)},
  {id:'output', label:uiText("输出 token"), value:o => fmtTokens(o.tokens?.output), detail:o => `${uiText("推理")} `+fmtTokens(o.tokens?.reasoning)},
  {id:'failures', label:uiText("失败轮次"), value:o => o.failedTurns ?? 0, detail:o => o.failedTurns ? uiText("查看失败记录 →") : uiText("所选时段"), href:o => o.failedTurns && failedTurnsLink(o)},
];
function durationLabel(ms) {
  return ms >= 1000 && ms < 60000 ? (ms/1000).toFixed(2)+` ${uiText("秒")}` : fmtMs(ms);
}
function failedTurnsLink(ov) {
  return '#/failed-turns/'+Date.parse(ov.from)+'/'+Date.parse(ov.to);
}
const metricStorageKey = 'nekodispatch.overview.metrics.v1';
function loadOverviewMetrics() {
  try {
    const saved = JSON.parse(localStorage.getItem(metricStorageKey));
    if (Array.isArray(saved)) return new Set(saved.filter(id => overviewMetrics.some(m => m.id === id)));
  } catch { /* Preferences also work in memory when storage is unavailable. */ }
  return new Set(['tasks','total','slowest']);
}
const visibleMetrics = loadOverviewMetrics();
let overviewDomain = null, overviewSelection = null, previousOverviewPath = '';
function overviewPath() {
  return overviewSelection ? '/api/overview?from=' + overviewSelection.from + '&to=' + overviewSelection.to : '/api/overview?hours=168';
}

function overviewShell() {
  return `<header class="page-heading overview-heading">
    <div class="page-title"><h1>${uiText("概览")}</h1></div>
    <div class="overview-brush" role="group" aria-label="${uiText("统计时间范围")}">
      <div class="overview-brush-head"><span>${uiText("统计范围")}</span>
        <button type="button" id="overview-period" class="mono" title="${uiText("编辑起止时间")}" aria-haspopup="dialog" disabled>${uiText("载入中…")}</button>
        <button type="button" id="overview-reset" title="${uiText("恢复最近 7 天")}" hidden>${uiText("重置")}</button>
      </div>
      <div class="overview-rail">
        <div id="overview-axis" class="overview-axis" role="group" aria-label="${uiText("拖动选择统计区间")}" inert>
          <div class="overview-track"><div class="overview-band"></div></div>
          ${['from','to'].map((key,i) => '<button type="button" class="overview-handle" data-edge="'+key+'" role="slider" aria-label="'+(i?uiText("结束时间"):uiText("开始时间"))+'"></button>').join('')}
        </div>
        <div class="overview-axis-labels mono" aria-hidden="true"><span id="overview-start"></span><span id="overview-middle"></span><span id="overview-end"></span></div>
      </div>
    </div>
    <button type="button" id="overview-config" class="card-action" aria-controls="overview-options" aria-expanded="false">${uiText("显示指标")}</button>
    </header>
    <fieldset id="overview-options" class="overview-options" hidden><legend>${uiText("显示指标")}</legend>
      ${overviewMetrics.map(m => '<label><input type="checkbox" value="'+m.id+'" '+(visibleMetrics.has(m.id)?'checked':'')+'>'+m.label+'</label>').join('')}
    </fieldset>
    <section class="panel overview-panel" aria-label="${uiText("所选时段统计")}">
      <div id="overview-history" class="overview-metrics"></div>
      <div id="overview-task-usage" class="overview-task-usage" hidden></div>
      <div id="overview-failures" class="overview-issue" hidden></div>
      <div class="overview-plot-head"><h2>${uiText("时段用量")}</h2></div>
      <div id="overview-plot" class="overview-plot"></div>
      <div id="overview-error" role="status" class="action-error"></div>
    </section>
    <section id="overview-deliveries" class="panel overview-deliveries page-section" hidden aria-label="${uiText("当前待处理")}"></section>
    <section class="page-section"><div class="section-heading"><div class="overview-live-title"><h2>${uiText("实时会话")}</h2><span id="overview-live-kpi"></span></div><a class="backlink" href="#/sessions">${uiText("全部任务 →")}</a></div><div id="overview-live"></div></section>`;
}

function drawOverviewMetrics(app, ov) {
  const panel = $('#overview-task-usage',app);
  const tasks = ov.tasks || [];
  if (!tasks.length || !(visibleMetrics.has('tasks') || visibleMetrics.has('total'))) panel.hidden = true;
  const html = overviewMetrics.filter(m => visibleMetrics.has(m.id)).map(m => {
    const href = m.href?.(ov);
    const content = `<span>${esc(m.label)}</span><strong>${esc(m.value(ov))}</strong><small>${esc(m.detail(ov))}</small>`;
    if (href) return `<a class="overview-stat actionable" href="${esc(href)}">${content}</a>`;
    if (m.breakdown && tasks.length) return `<button type="button" class="overview-stat actionable" data-breakdown="${m.id}" aria-controls="overview-task-usage" aria-expanded="${!panel.hidden}">${content}</button>`;
    return '<div class="overview-stat">'+content+'</div>';
  }).join('');
  const history = $('#overview-history',app);
  const focused = document.activeElement?.dataset?.breakdown;
  if (paintHTML(history,html) && focused) history.querySelector('[data-breakdown="'+focused+'"]')?.focus({preventScroll:true});
  if (!panel.hidden) {
    const total = ov.tokens?.total || 0;
    const rows = tasks.map(t => `<tr><td><a href="#/session/${encodeURIComponent(t.key)}">${esc(t.title || t.key)}</a></td>
      <td>${t.turns}</td><td>${usageNumber.format(t.tokens)}</td><td>${total ? pct(t.tokens/total) : '—'}</td></tr>`).join('');
    paintHTML(panel, `<table><caption>${uiText("任务用量明细")}</caption><thead><tr><th>${uiText("任务")}</th><th>${uiText("轮次")}</th><th>Token</th><th>${uiText("占比")}</th></tr></thead><tbody>${rows}</tbody></table>`);
  }
  const issues = $('#overview-failures',app);
  const pending = ov.pendingFailedTurns ?? ov.failedTurns;
  issues.hidden = !pending;
  if (!issues.hidden) paintHTML(issues,`<a href="#/pending-failures/${Date.parse(ov.from)}/${Date.parse(ov.to)}">${uiText("所选时段有 {n} 个失败轮次待处理 · 查看记录 →",{n:pending})}</a>`);
}

function drawDeliveryIssues(app, issues, pending) {
  const el = $('#overview-deliveries',app);
  if (pending?.length) {
    el.hidden=false;
    const total=pending.reduce((sum,t)=>sum+t.count,0);
    paintHTML(el,`<h2>${uiText("当前待处理")}</h2><p>${total} ${uiText("次执行需要处理")}</p>`+pending.map(t=>{
      const actions=[t.interruptions ? `${uiText("核实中断")} ${t.interruptions}` : '',t.deliveries ? `${uiText("补发通知")} ${t.deliveries}` : ''].filter(Boolean).join(' · ');
      return `<a href="${historyLink(t.key,'pending')}">${esc(t.title || t.key)} · ${actions} →</a>`;
    }).join(''));
    return;
  }
  el.hidden = !issues?.length;
  if (el.hidden) return;
  const count = issues.reduce((sum,t) => sum+t.count,0);
  paintHTML(el,`<h2>${uiText("当前待处理")}</h2><p>${count} ${uiText("条结果通知投递失败")}</p>`+issues.map(t =>
    `<a href="#/session/${encodeURIComponent(t.key)}">${esc(t.title || t.key)} · ${t.count} ${uiText("条 →")}</a>`).join(''));
}

const usageDay = new Intl.DateTimeFormat(uiLocale, {month:'2-digit', day:'2-digit'});
const usageClock = new Intl.DateTimeFormat(uiLocale, {hour:'2-digit', minute:'2-digit', hourCycle:'h23'});
const usageNumber = new Intl.NumberFormat(uiLocale);

function usagePeriods(ov) {
  const buckets = ov.buckets || [];
  return buckets.map((bucket, i) => ({
    from: new Date(bucket.start), to: new Date(buckets[i+1]?.start || ov.to),
    input: bucket.input || 0, output: bucket.output || 0, turns: bucket.turns || 0,
    total: (bucket.input || 0) + (bucket.output || 0),
  })).filter(row => row.total > 0);
}

function usagePeriodLabel(from, to) {
  const end = from.toDateString() === to.toDateString() ? usageClock.format(to) : dt(to);
  return dt(from) + ' – ' + end;
}

function usageChartData(ov) {
  const rows = usagePeriods(ov);
  const peak = Math.max(0, ...rows.map(row => row.total));
  // Round the upper tick up without exaggerating small differences between columns.
  const magnitude = 10 ** Math.floor(Math.log10(peak || 1));
  const tickStep = Math.max(1, magnitude / 2);
  const roundedPeak = Math.ceil(peak / tickStep) * tickStep;
  const ceiling = Math.max(2, Math.ceil(roundedPeak / 2) * 2);
  return {rows, peak, ceiling};
}

function usagePlot(ov, chart) {
  const {rows, peak, ceiling} = chart;
  if (!rows.length) {
    const previous = ov.previousUsage;
    const message = ov.turns ? uiText("此时段有已完成轮次，记录的 Token 用量为 0") : uiText("此时段没有已完成轮次");
    const link = previous ? `<a href="#/turn/${encodeURIComponent(previous.id)}">${uiText("上一次用量 ·")} ${esc(dt(previous.finishedAt))} · ${fmtTokens(previous.input+previous.output)} token ›</a>` : '';
    return '<div class="overview-empty"><span>'+message+'</span>'+link+'</div>';
  }
  const columns = rows.map((row,i) => {
    const value = usageNumber.format(row.total);
    const label = usagePeriodLabel(row.from,row.to) + uiText("，") + value + ' token' + (row.total === peak ? uiText("，最高用量") : '');
    return `<button type="button" data-column="${i}" class="usage-column" aria-label="${esc(label)}" aria-controls="usage-detail" aria-pressed="false">
      <span class="usage-glyph" style="--height:${row.total / ceiling * 100}%"><span class="usage-value">${value}</span></span>
      <span class="usage-tick"><span>${usageDay.format(row.from)}</span><span>${usageClock.format(row.from)}</span></span>
    </button>`;
  }).join('');
  return `<div class="usage-figure"><div class="usage-chart">
    <div class="usage-caption"><span>Token</span><span>${rows.length} ${uiText("个有用量的时段")}</span></div>
    <div class="usage-graph"><div class="usage-scale" aria-hidden="true">
      <span>${usageNumber.format(ceiling)}</span><span>${usageNumber.format(ceiling/2)}</span><span>0</span>
    </div><div class="usage-scroll"><div class="usage-columns" role="group" aria-label="${uiText("有用量的时段，按开始时间排列")}" style="--count:${rows.length}">
      ${columns}</div></div></div>
    </div><aside id="usage-detail" class="usage-detail" aria-label="${uiText("选中时段的用量明细")}" aria-live="polite"></aside></div>`;
}

function selectUsageColumn(plot, index) {
  const chart = plot.chart;
  const row = chart?.rows[index];
  if (!row) return;
  // Anchor the selection inside the interval as rolling bucket boundaries move.
  plot.selectedTime = (+row.from + +row.to) / 2;
  for (const column of plot.querySelectorAll('[data-column]')) {
    const selected = Number(column.dataset.column) === index;
    column.setAttribute('aria-pressed', String(selected));
    column.tabIndex = selected ? 0 : -1;
  }
  paintHTML($('#usage-detail',plot), `
    <div class="usage-detail-head"><h3>${uiText("时段明细")}</h3>${row.total === chart.peak ? `<span>${uiText("峰值")}</span>` : ''}</div>
    <p class="usage-detail-time">${esc(usagePeriodLabel(row.from,row.to))}</p>
    <dl><div><dt>${uiText("输入")}</dt><dd>${usageNumber.format(row.input)}</dd></div>
      <div><dt>${uiText("输出")}</dt><dd>${usageNumber.format(row.output)}</dd></div>
      <div><dt>${uiText("完成轮次")}</dt><dd>${row.turns}</dd></div></dl>`);
}

function drawUsagePlot(app, ov, changedWindow) {
  const plot = $('#overview-plot',app);
  const chart = usageChartData(ov);
  const sameWindow = !changedWindow && plot.chart;
  if (!sameWindow) plot.followPeak = true;
  const selected = plot.followPeak ? -1 : chart.rows.findIndex(row => +row.from <= plot.selectedTime && plot.selectedTime < +row.to);
  if (selected < 0) plot.followPeak = true;
  const index = selected < 0 ? chart.rows.findIndex(row => row.total === chart.peak) : selected;
  const focused = document.activeElement?.hasAttribute('data-column') && plot.contains(document.activeElement);
  const scrollLeft = sameWindow ? $('.usage-scroll',plot)?.scrollLeft : 0;
  plot.chart = chart;
  const changed = paintHTML(plot,usagePlot(ov,chart));
  if (index < 0) return;
  selectUsageColumn(plot,index);
  if (changed) {
    const scroller = $('.usage-scroll',plot);
    if (scroller) scroller.scrollLeft = scrollLeft || 0;
    const column = plot.querySelectorAll('[data-column]')[index];
    if (focused) column.focus({preventScroll:true});
    if (column && (focused || !sameWindow)) revealUsageColumn(column);
  }
}

function revealUsageColumn(column) {
  const scroller = column.closest('.usage-scroll');
  const view = scroller.getBoundingClientRect(), item = column.getBoundingClientRect();
  if (item.left < view.left) scroller.scrollLeft += item.left - view.left;
  else if (item.right > view.right) scroller.scrollLeft += item.right - view.right;
}

function paintOverviewAxis(app, domain, selection) {
  const axis = $('#overview-axis', app);
  const span = domain.to - domain.from;
  for (const thumb of axis.querySelectorAll('[data-edge]')) {
    const edge = thumb.dataset.edge, time = selection[edge];
    const minSpan = Math.min(60000, span);
    axis.style.setProperty('--'+edge, (time-domain.from)/span*100+'%');
    thumb.setAttribute('aria-valuemin', edge === 'from' ? domain.from : selection.from + minSpan);
    thumb.setAttribute('aria-valuemax', edge === 'from' ? selection.to - minSpan : domain.to);
    thumb.setAttribute('aria-valuenow', time);
    thumb.setAttribute('aria-valuetext', dt(time));
  }
  $('#overview-period', app).textContent = dt(selection.from) + ' — ' + dt(selection.to);
  $('#overview-period',app).setAttribute('aria-label', uiText("编辑统计范围，")+dt(selection.from)+` ${uiText("至")} `+dt(selection.to));
  $('#overview-start', app).textContent = usageDay.format(domain.from);
  $('#overview-middle', app).textContent = usageDay.format(domain.from + span / 2);
  $('#overview-end', app).textContent = usageDay.format(domain.to);
}

function useOverviewWindow(domain, selection = null) {
  overviewDomain = domain;
  overviewSelection = selection;
  return renderOverview();
}

function bindOverviewAxis(app) {
  const axis = $('#overview-axis', app);
  let drag = null;
  function point(ev) {
    const rect = axis.getBoundingClientRect(), d = drag.domain;
    const ratio = Math.max(0,Math.min(1,(ev.clientX-rect.left)/rect.width));
    if (ratio === 0 || ratio === 1) return ratio ? d.to : d.from;
    return Math.max(d.from, Math.min(d.to, Math.round((d.from+ratio*(d.to-d.from))/60000)*60000));
  }
  function move(ev) {
    const t = point(ev), s = drag.selection, d = drag.domain;
    const min = Math.min(60000, d.to-d.from);
    if (drag.edge === 'from') s.from = Math.min(t, Math.max(d.from,s.to-min));
    else if (drag.edge === 'to') s.to = Math.max(t, Math.min(d.to,s.from+min));
    else {
      s.from = Math.min(t, drag.anchor);
      s.to = Math.max(t, drag.anchor);
      if (s.to-s.from < min) {
        s.to = Math.min(d.to,s.from+min);
        s.from = s.to-min;
      }
    }
    paintOverviewAxis(app, d, s);
  }
  axis.onpointerdown = ev => {
    if (!ev.isPrimary || ev.button !== 0 || !axis.domain || axis.inert) return;
    const edge = ev.target.closest('[data-edge]')?.dataset.edge;
    drag = {id:ev.pointerId, edge, domain:axis.domain, selection:{...axis.selection}, x:ev.clientX};
    drag.anchor = point(ev);
    axis.dragging = true;
    axis.setPointerCapture(ev.pointerId);
  };
  axis.onpointermove = ev => { if (drag?.id === ev.pointerId && (drag.edge || Math.abs(ev.clientX-drag.x)>2)) move(ev); };
  axis.onpointerup = ev => {
    if (drag?.id !== ev.pointerId) return;
    const done = drag, moved = Math.abs(ev.clientX-drag.x)>2;
    if (moved) move(ev);
    drag = null;
    axis.dragging = false;
    if (moved) useOverviewWindow(done.domain, done.selection);
    else paintOverviewAxis(app, axis.domain, axis.selection);
  };
  axis.onlostpointercapture = axis.onpointercancel = () => {
    if (!drag) return;
    drag = null; axis.dragging = false;
    paintOverviewAxis(app, axis.domain, axis.selection);
  };
  axis.onkeydown = ev => {
    const edge = ev.target.dataset.edge, d = axis.domain;
    if (!edge || !d || axis.inert) return;
    const s = {...axis.selection};
    const step = ev.shiftKey ? 600000 : 60000;
    const min = Math.min(60000,d.to-d.from);
    const lo = edge === 'from' ? d.from : s.from+min;
    const hi = edge === 'from' ? s.to-min : d.to;
    const values = {ArrowLeft:s[edge]-step,ArrowDown:s[edge]-step,ArrowRight:s[edge]+step,ArrowUp:s[edge]+step, Home:lo, End:hi};
    if (!(ev.key in values)) return;
    ev.preventDefault();
    s[edge] = Math.max(lo,Math.min(hi,values[ev.key]));
    useOverviewWindow(d,s);
  };
}

function localMinute(ms) {
  const d = new Date(ms);
  return new Date(ms-d.getTimezoneOffset()*60000).toISOString().slice(0,16);
}

function overviewDates(initial, latest) {
  const dialog = document.createElement('dialog');
  dialog.className = 'card-dialog overview-dates';
  dialog.setAttribute('aria-labelledby','overview-date-title');
  dialog.innerHTML = `<form><h2 id="overview-date-title">${uiText("自定义时间范围")}</h2>
    <label for="overview-from">${uiText("开始时间")}</label><input id="overview-from" type="datetime-local" required>
    <label for="overview-to">${uiText("结束时间")}</label><input id="overview-to" type="datetime-local" required>
    <p class="page-note">${uiText("本地时间，单次最多 30 天。")}</p>
    <div class="dialog-actions"><button type="button" class="card-action">${uiText("取消")}</button><button class="card-action primary">${uiText("应用")}</button></div></form>`;
  const start = $('#overview-from',dialog), end = $('#overview-to',dialog);
  start.value = localMinute(initial.from); end.value = localMinute(initial.to);
  start.max = end.max = localMinute(latest);
  const form = $('form',dialog);
  form.oninput = () => end.setCustomValidity('');
  form.onsubmit = ev => {
    ev.preventDefault();
    const from = new Date(start.value).getTime(), to = new Date(end.value).getTime();
    if (!(to > from && to-from <= timelineSpan)) {
      end.setCustomValidity(uiText("结束时间须晚于开始时间，间隔最多 30 天")); end.reportValidity(); return;
    }
    dialog.close();
    const right = Math.min(latest, from + timelineSpan);
    useOverviewWindow({from:right-timelineSpan, to:right}, {from,to});
  };
  const close = () => dialog.close();
  $('button[type="button"]',dialog).onclick = close;
  window.addEventListener('hashchange', close, {once:true});
  dialog.onclose = () => {
    window.removeEventListener('hashchange', close);
    dialog.remove();
  };
  document.body.append(dialog); dialog.showModal();
}

function bindOverviewControls(app) {
  bindOverviewAxis(app);
  $('#overview-history',app).onclick = ev => {
    if (!ev.target.closest('[data-breakdown]') || !app.overviewData) return;
    const panel = $('#overview-task-usage',app);
    panel.hidden = !panel.hidden;
    drawOverviewMetrics(app,app.overviewData);
  };
  const plot = $('#overview-plot',app);
  plot.onclick = ev => {
    const column = ev.target.closest('[data-column]');
    if (!column) return;
    plot.followPeak = false;
    selectUsageColumn(plot,Number(column.dataset.column));
  };
  plot.onkeydown = ev => {
    const column = ev.target.closest('[data-column]');
    if (!column) return;
    const i = Number(column.dataset.column), last = plot.chart.rows.length - 1;
    const keys = {ArrowLeft:Math.max(0,i-1), ArrowRight:Math.min(last,i+1), Home:0, End:last};
    if (!(ev.key in keys)) return;
    ev.preventDefault();
    plot.followPeak = false;
    selectUsageColumn(plot,keys[ev.key]);
    const next = plot.querySelectorAll('[data-column]')[keys[ev.key]];
    next.focus({preventScroll:true});
    revealUsageColumn(next);
  };
  $('#overview-reset',app).onclick = () => useOverviewWindow(null);
  $('#overview-period',app).onclick = () => {
    const axis = $('#overview-axis',app);
    if (axis.selection) overviewDates(axis.selection, axis.latest);
  };
  const config = $('#overview-config',app), options = $('#overview-options',app);
  config.onclick = () => {
    options.hidden = !options.hidden;
    config.setAttribute('aria-expanded', String(!options.hidden));
  };
  options.onchange = ev => {
    const checkbox = ev.target;
    if (checkbox.checked) visibleMetrics.add(checkbox.value);
    else visibleMetrics.delete(checkbox.value);
    try { localStorage.setItem(metricStorageKey, JSON.stringify([...visibleMetrics])); } catch { /* session only */ }
    if (app.overviewData) drawOverviewMetrics(app, app.overviewData);
  };
}

async function renderOverview() {
  const app = $('#app'), target = location.hash, path = overviewPath();
  if (!$('#overview-history',app)) {
    app.innerHTML = overviewShell();
    bindOverviewControls(app);
  }
  if (previousOverviewPath !== path && previousOverviewPath.includes('?from=')) historyCache.delete(previousOverviewPath);
  previousOverviewPath = path;
  const current = () => location.hash === target && overviewPath() === path && $('#overview-history',app);
  const axis = $('#overview-axis',app);
  const changedWindow = axis.appliedPath !== path;
  if (changedWindow) {
    $('#overview-plot',app).setAttribute('aria-busy','true');
    $('#overview-history',app).setAttribute('aria-busy','true');
    axis.inert = !overviewSelection;
    if (overviewSelection) {
      axis.domain = overviewDomain;
      axis.selection = overviewSelection;
      if (!axis.dragging) paintOverviewAxis(app, axis.domain, axis.selection);
    }
  }
  $('#overview-reset',app).hidden = !overviewSelection;
  let ov;
  try {
    ov = await historyAPI(path);
    if (!state.liveAt || Object.keys(state.live).length) {
      try { rememberCards(await historyAPI('/api/sessions')); } catch { /* SSE may still provide live cards. */ }
    }
  } catch (e) {
    if (current()) {
      $('#overview-error',app).textContent = uiText("统计加载失败：")+e.message;
      if (changedWindow) {
        paintHTML($('#overview-history',app),'');
        paintHTML($('#overview-plot',app),'');
        $('#overview-plot',app).chart = null;
        for (const id of ['overview-task-usage','overview-failures','overview-deliveries']) $('#'+id,app).hidden = true;
        app.overviewData = null;
      }
    }
    return;
  }
  if (!current()) return;
  $('#overview-error',app).textContent = '';
  if (app.overviewData !== ov || changedWindow) {
    drawOverviewMetrics(app,ov);
    drawDeliveryIssues(app,ov.failedDeliveries,ov.pendingTasks);
    drawUsagePlot(app,ov,changedWindow);
    app.overviewData = ov;
    axis.appliedPath = path;
  }
  axis.inert = false;
  $('#overview-plot',app).removeAttribute('aria-busy');
  $('#overview-history',app).removeAttribute('aria-busy');
  axis.latest = Date.parse(ov.generatedAt || ov.to) || Date.now();
  const end = Date.parse(ov.to) || axis.latest;
  axis.domain = overviewDomain || {from:end-timelineSpan, to:end};
  axis.selection = overviewSelection || {from:Date.parse(ov.from) || end-7*overviewDay, to:end};
  if (!axis.dragging) paintOverviewAxis(app,axis.domain,axis.selection);
  $('#overview-period',app).disabled = false;
  const sessions = liveSessions();
  const active = sessions.filter(s => s.state === 'running' || s.state === 'waiting').length;
  paintHTML($('#overview-live-kpi',app), uiText("{count} 个 · 运行中 {active}",{count:sessions.length,active}));
  paintHTML($('#overview-live',app),liveCards(sessions,6));
  bindCardActions($('#overview-live',app));
}
