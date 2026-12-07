// The login page reads the same preference before dashboard assets are available.
const localeCookie = 'nekodispatch_locale';
function dashboardLocale(cookie, requested) {
  const saved = cookie.split(';').map(part => part.trim()).find(part => part.startsWith(localeCookie + '='));
  return [requested, saved?.slice(localeCookie.length + 1)].find(value => value === 'en' || value === 'zh-CN') || 'en';
}

const localeURL = new URL(location.href);
function savedLocaleCookie() {
  try { return document.cookie || ''; } catch { return ''; }
}
const uiLocale = dashboardLocale(savedLocaleCookie(), localeURL.searchParams.get('lang'));

// Translate only authored interface messages. Values supplied by the user, models,
// or integrations stay in their original language and are escaped by their renderer.
const pluralRules = new Intl.PluralRules(uiLocale);
function uiText(message, values) {
  let template = uiLocale === 'en' && Object.hasOwn(englishMessages, message) ? englishMessages[message] : message;
  if (template && typeof template === 'object') template = template[pluralRules.select(values?.count)] || template.other;
  if (!values) return template;
  return template.replace(/\{(\w+)\}/g, (match, key) => Object.hasOwn(values, key) ? values[key] : match);
}

// Go joins validation failures with newlines. Preserve details from the runtime
// when a line has no translation.
function uiError(message) {
  if (typeof message !== 'string' || uiLocale !== 'en') return message;
  return message.split('\n').map(line => {
    const missingPackage = /^当前工作区不可用的角色包：(.+)，请重新选择角色$/.exec(line);
    if (missingPackage) return uiText("当前工作区不可用的角色包：{package}，请重新选择角色", {package:missingPackage[1]});
    return uiText(line);
  }).join('\n');
}

function initLanguageSwitch(hasDraft) {
  if (localeURL.searchParams.has('lang')) {
    // Keep the URL preference when the browser blocks cookie storage.
    try { document.cookie = localeCookie + '=' + uiLocale + '; Path=/; Max-Age=31536000; SameSite=Lax'; } catch { /* Read-only cookie store. */ }
    if (savedLocaleCookie().split(';').some(part => part.trim() === localeCookie + '=' + uiLocale)) {
      localeURL.searchParams.delete('lang');
      history.replaceState(history.state, '', localeURL);
    }
  }
  document.documentElement.lang = uiLocale;
  for (const el of document.querySelectorAll('[data-i18n]')) el.textContent = uiText(el.dataset.i18n);
  for (const el of document.querySelectorAll('[data-i18n-aria]')) el.setAttribute('aria-label', uiText(el.dataset.i18nAria));
  const link = document.getElementById('language-switch');
  const next = uiLocale === 'en' ? 'zh-CN' : 'en';
  link.lang = link.hreflang = next;
  link.textContent = next === 'en' ? 'English' : '简体中文';
  function updateLink() {
    const url = new URL(location.href);
    url.searchParams.set('lang', next);
    link.href = url.href;
  }
  updateLink();
  window.addEventListener('hashchange', updateLink);
  link.onclick = event => {
    if (hasDraft() && !window.confirm(uiText("切换语言会重新加载页面，放弃未发送的内容吗？"))) event.preventDefault();
  };
}
