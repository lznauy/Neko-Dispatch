const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {dashboard} = require('./test_dom.cjs');

test('dashboard defaults to English and accepts only supported language preferences', () => {
  const page = dashboard(() => ({}), '#/overview', '');
  assert.equal(page.run('uiLocale'), 'en');
  assert.equal(page.run("dashboardLocale('theme=dark; nekodispatch_locale=zh-CN', 'invalid')"), 'zh-CN');
  assert.equal(page.run("dashboardLocale('nekodispatch_locale=zh-CN', 'en')"), 'en');
  assert.equal(page.run("uiText('{count} 轮', {count:1})"), '1 turn');
  assert.equal(page.run("uiText('{count} 轮', {count:2})"), '2 turns');
  assert.equal(page.run("uiError('工作区无效\\n请选择已登记的工作区')"), 'Invalid workspace\nChoose a registered workspace');
  assert.equal(page.run("uiError('provider detail')"), 'provider detail');
});

test('switching language keeps the current route and uses the same preference as login', () => {
  const localized = dashboard(() => ({}), '#/sessions', 'en', '?shot&lang=zh-CN');
  const link = {};
  const {document, location} = localized.context;
  localized.context.history = {replaceState:(_, __, url) => { location.href = url.href; }};
  document.documentElement = {};
  document.getElementById = () => link;
  localized.run('initLanguageSwitch(() => false)');
  assert.equal(localized.context.document.documentElement.lang, 'zh-CN');
  assert.match(localized.context.document.cookie, /^nekodispatch_locale=zh-CN;/);
  assert.equal(new URL(link.href).hash, '#/sessions');
  assert.equal(new URL(link.href).searchParams.get('lang'), 'en');
  assert.ok(new URL(link.href).searchParams.has('shot'));
  assert.equal(link.textContent, 'English');
});

test('conversation content and task names keep their original language and escaping', () => {
  const page = dashboard(() => ({}), '#/session/demo', 'en');
  const html = page.run("chatTurnHTML({id:'demo',number:1,userInput:'任务',assistantReply:'工作区 <example>'},false)");
  assert.match(html,/View details for turn 1/);
  assert.match(html,/任务/);
  assert.equal(page.run("conversationTitle({title:'初始对话',defaultTitle:true})"),'Initial conversation');
  assert.equal(page.run("conversationTitle({title:'初始对话'})"),'初始对话');
  assert.match(html,/工作区 &lt;example&gt;/);
  assert.match(page.run("cardSummary({row:{chatId:'id'},card:{key:'id',title:'工作区'},status:'Idle'})"), /class="card-name" title="工作区"/);
  const chinese = dashboard(() => ({}), '#/overview', 'zh-CN');
  assert.equal(chinese.run("uiText('{count} 轮', {count:1})"), '1 轮');
});

test('the English catalog covers literal UI messages and the static shell', () => {
  const page = dashboard(() => ({}));
  const messages = page.run('englishMessages');
  const dir = path.join(__dirname, 'static');
  for (const file of fs.readdirSync(dir).filter(f=>f.endsWith('.js') || f==='index.html')) {
    const source = fs.readFileSync(path.join(dir,file),'utf8');
    const keys = file==='index.html' ? /data-i18n(?:-aria)?="([^"]+)"/g : /uiText\((["'])([^"']+)\1/g;
    for (const match of source.matchAll(keys)) {
      const key = match.at(-1);
      assert.ok(Object.hasOwn(messages,key), file+' is missing a translation for '+key);
    }
  }
});
