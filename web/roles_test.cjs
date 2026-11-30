const assert = require('node:assert/strict');
const {test} = require('node:test');
const fs = require('node:fs');
const {dashboard} = require('./test_dom.cjs');

function rolesPage(roles, catalog, writable = false) {
  const page = dashboard(path => {
    if (path === '/api/definitions') return {definitions:[], roles, writable};
    if (path === '/api/role-packages') return Promise.resolve(catalog(new URL(path,'http://localhost').searchParams.get('workspace'))).then(result=>({
      roles:result.roles.map(role=>({source:role.id.split('/')[0],main:true,delegated:true,...role})),
      errors:result.errors || {}
    }));
    throw Error('Unexpected request ' + path);
  }, '#/definitions/roles');
  page.run(fs.readFileSync(__dirname + '/static/definitions.js', 'utf8'));
  const slot = id=>page.app.querySelector('#'+id);
  return {
    render: ()=>page.run("renderDefinitions('roles')"),
    contents: ()=>slot('role-results').innerHTML,
    notice: ()=>slot('role-scan-status').textContent,
    markup: ()=>page.app.innerHTML
  };
}

test('discovered packages stay visible with only the default role and a read-only viewer', async () => {
  const packages = ['archaeologist','debugger','fix-reviewer','reviewer'].map(name=>({id:'user/'+name,description:name}));
  const page = rolesPage([{id:'default',name:'默认角色',inUse:true}], ()=>({roles:packages}));
  await page.render();
  for (const pkg of packages) assert.ok(page.contents().includes(pkg.id),pkg.id);
  assert.match(page.contents(),/默认角色/);
  assert.doesNotMatch(page.contents(),/data-template-role/);
});

test('scan failure keeps registrations and avoids reporting packages missing', async () => {
  const page=rolesPage([{id:'1',name:'已绑定',package:'user/one'}],()=>{throw Error('角色扫描失败');});
  await page.render();
  assert.match(page.contents(),/已绑定/);
  assert.doesNotMatch(page.contents(),/未发现该包/);
  assert.match(page.notice(),/角色扫描失败/);
});

test('a registered package and its scanned description share one row; template shortcuts use the saved ID or the discovered selector', async () => {
  const page=rolesPage([{id:'1',name:'已绑定',package:'user/one'}],()=>({roles:[
    {id:'user/one',description:'检查代码'},{id:'user/two'}],errors:{user:'bad manifest'}}),true);
  await page.render();
  assert.equal(page.contents().match(/<code class="role-package-id">user\/one<\/code>/g).length,1);
  assert.match(page.contents(),/检查代码/);
  assert.match(page.contents(),/data-template-role="user\/two"/);
  assert.match(page.contents(),/data-template-role="1"/);
  assert.doesNotMatch(page.contents(),/data-template-role="user\/one"/);
  assert.match(page.notice(),/bad manifest/);
});

test('global management has no workspace selector or project catalog request', async () => {
  const page=rolesPage([],workspace=>{
    assert.equal(workspace,null);
    return {roles:[{id:'user/reviewer'}]};
  },true);
  await page.render();
  assert.match(page.contents(),/user\/reviewer/);
  assert.doesNotMatch(page.markup(),/role-project-view|role-scope"|项目角色/);
});

test('built-in packages come from the catalog and can coexist with user packages of the same name', async () => {
  const packages=[{id:'builtin/coder',description:'来自清单的职责'},{id:'user/coder'}];
  const page=rolesPage([{id:'r',name:'代码角色',package:'builtin/coder'}],()=>({roles:packages}),true);
  await page.render();
  assert.match(page.contents(),/系统角色[\s\S]*builtin\/coder/);
  assert.match(page.contents(),/来自清单的职责/);
  assert.doesNotMatch(page.contents(),/explore|data-template-role="builtin\/coder"/);
  assert.doesNotMatch(page.contents(),/未登记|登记角色/);
  packages.push({id:'builtin/explore'});
  await page.render();
  assert.match(page.contents(),/data-template-role="builtin\/explore"/);
  assert.match(page.contents(),/data-template-role="user\/coder"/);
});

test('default entry, built-in packages and user configurations have distinct counts', async () => {
  const page=rolesPage([
    {id:'saved-user',name:'Alpha',package:'user/alpha'},
    {id:'saved-builtin',name:'explore',package:'builtin/explore'},
    {id:'default',name:'默认 Agent',inUse:true}
  ],()=>({roles:[{id:'builtin/explore'},{id:'user/alpha'},{id:'user/beta'},{id:'builtin/coder'}]}),true);
  await page.render();
  const groups=[...page.contents().matchAll(/<section class="role-section">([\s\S]*?)<\/section>/g)].map(match=>match[1]);
  const names=group=>[...group.matchAll(/<strong>(.*?)<\/strong>/g)].map(match=>match[1]);
  assert.equal(groups.length,2);
  assert.doesNotMatch(page.contents(),/<table|继承默认/);
  assert.deepEqual(names(groups[0]),['默认 Agent','coder','explore']);
  assert.match(groups[0],/系统角色/);
  assert.match(groups[0],/2 个角色包 · 1 项配置/);
  assert.deepEqual(names(groups[1]),['Alpha','beta']);
  assert.match(groups[1],/data-role-edit="0"/);
  const shortcuts=page.contents().matchAll(/data-template-role="([^"]+)"/g);
  assert.deepEqual([...shortcuts].map(m=>m[1]),['default','builtin/coder','saved-builtin','saved-user','user/beta']);
});

test('Super delegates appear with their reported ID and usage only in the global directory', async () => {
  const page=rolesPage([],()=>({roles:[{id:'builtin/executor',main:false,required_role:'coordinator',description:'Runtime delegate'}]}),true);
  await page.render();
  assert.match(page.contents(),/Super Agent 内置角色/);
  assert.match(page.contents(),/builtin\/executor/);
  assert.match(page.contents(),/Runtime delegate/);
  assert.match(page.contents(),/仅限 Super 委托/);
  assert.doesNotMatch(page.contents(),/data-template-role|data-role-edit/);
});

test('a saved binding to a delegate stays repairable and has no template shortcut', async () => {
  const page=rolesPage([{id:'old',name:'旧配置',package:'builtin/executor'}],()=>({roles:[{id:'builtin/executor',main:false,required_role:'coordinator',description:'委托执行'}]}),true);
  await page.render();
  assert.doesNotMatch(page.contents(),/未发现该包|data-template-role/);
  assert.match(page.contents(),/data-role-edit="0"/);
  assert.match(page.contents(),/仅限 Super 委托/);
});

test('task role choices use only the current workspace catalog', async () => {
  const page=dashboard(path=>{
    if(path==='/api/definitions')return {roles:[{id:'preset',name:'全局预设',package:'user/shared'}]};
    const workspace=new URL(path,'http://localhost').searchParams.get('workspace');
    return {roles:['user/shared','builtin/coder',...(workspace==='a'?['project/review']:[])].map(id=>({id,source:id.split('/')[0],main:true})),errors:{}};
  });
  page.context.URLSearchParams=URLSearchParams;
  page.run(fs.readFileSync(__dirname+'/static/definitions.js','utf8'));
  for(const workspace of ['a','b','']){
    const result=await page.run('taskRoleChoices({workspace:'+JSON.stringify(workspace)+'})');
    assert.deepEqual(Array.from(result.roles,r=>r.id),['preset','builtin/coder',...(workspace==='a'?['project/review']:[])]);
  }
});
