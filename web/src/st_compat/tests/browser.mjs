// Run with Node 22+ and a Chromium executable in CHROME_BIN.
import { buildSync } from 'esbuild';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import http from 'node:http';
import fs from 'node:fs';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import path from 'node:path';
process.chdir(fileURLToPath(new URL('..', import.meta.url)));
const chrome =
  process.env.CHROME_BIN ||
  (process.platform === 'darwin'
    ? '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
    : 'chromium');
// Resolve the same npm dependencies as the production bundle, keeping shims as real browser imports.
const runtime = buildSync({ entryPoints: [path.resolve('index.js')], bundle: true, format: 'esm', write: false }).outputFiles[0].text;
const profile = fs.mkdtempSync(path.resolve('tests/.profile-'));
const imports = fs
  .readdirSync('../../assets/st-shims', { recursive: true })
  .filter((x) => x.endsWith('.js'))
  .map((x) => '/' + x);
const server = http.createServer((req, res) => {
  const url = req.url.split('?')[0];
  const send = (data, type = 'text/javascript') => {
    res.setHeader('Content-Type', type);
    res.end(data);
  };
  res.setHeader('Content-Security-Policy', "script-src 'self'");
  if (url === '/src/st_compat/index.js') return send(runtime);
  if (url === '/')
    return send(
      '<body>pending<div id="vw-toast-root"></div><script type="module" src="/test.js"></script></body>',
      'text/html',
    );
  if (url === '/test.js')
    return send(`
 import {initSTCompat,loadSTExtensions,extensionLoader,eventSource,event_types as E} from '/src/st_compat/index.js'
 document.addEventListener('securitypolicyviolation',e=>document.body.textContent='violation '+e.blockedURI)
 const rt=initSTCompat()
 try {
 await Promise.all(${JSON.stringify(imports)}.map(url=>import(url)))
 rt.store.settings={name1:'Alice'}
 const startup=[]
 for(const key of [E.EXTENSIONS_FIRST_LOAD,E.APP_INITIALIZED,E.APP_READY])
   eventSource.on(key,()=>startup.push(key))
 await loadSTExtensions()
 let late=0
 eventSource.on(E.APP_READY,()=>late++)
 await extensionLoader.loadAllExtensions(rt)
 if(startup.join()!==[E.EXTENSIONS_FIRST_LOAD,E.APP_INITIALIZED,E.APP_READY].join()||late!==1)
   throw Error('startup '+startup+' late '+late)
 const st=await import('/script.js')
 const personas=await import('/scripts/personas.js')
 personas.initUserAvatar('test.png')
 if(st.user_avatar!=='test.png'||personas.user_avatar!==st.user_avatar)throw Error('avatar binding')
 if(st.chat!==rt.chat||st.characters!==rt.characters||st.chat_metadata!==rt.chat_metadata||
    st.extension_prompts!==rt.extension_prompts)throw Error('shared references')
 const {getRegexedString}=await import('/scripts/extensions/regex/engine.js')
 const rule={findRegex:'/a(b)/g',replaceString:'[$1]',placement:[1],minDepth:1,maxDepth:2}
 rt.extension_settings.regex=[{...rule,findRegex:'/(/'},rule]
 const characterOverride={extensions:{regex_scripts:[{...rule,findRegex:'b',replaceString:'c'}]}}
 if(getRegexedString('ab',1,{depth:1,characterOverride})!=='[c]'||
    getRegexedString('ab',1,{depth:3})!=='ab'||getRegexedString('ab',1,{isMarkdown:true})!=='ab')
    throw Error('regex filters')
 const {getEventSourceStream}=await import('/scripts/sse-stream.js')
 const input=new ReadableStream({start(c){
    for(const chunk of ['event: test\\rid: 7\\r','\\ndata: foo\\r\\ndata: bar\\r','\\n\\r\\n'])
        c.enqueue(new TextEncoder().encode(chunk))
    c.close()
 }})
 const {value}=await input.pipeThrough(getEventSourceStream()).getReader().read()
 if(value.event!=='test'||value.id!=='7'||value.data!=='foo\\nbar')throw Error('event stream')
 rt.store.settings.name1='Bob'
 const out=await rt.executeSlashCommands('/hello "C | D"')
 if(out.pipe!=='Bob C | D'||!window.readyOK||!window.clicked||rt.extensionLoadErrors.size)throw Error(JSON.stringify(out)+[...rt.extensionLoadErrors])
 document.body.textContent='CSP browser passed'
 }catch(e){document.body.textContent=String(e)}
 `);
  if (url === '/api/extensions/discover')
    return send(
      JSON.stringify([{ name: 'third-party/demo', manifest: { js: 'index.js' } }]),
      'application/json',
    );
  if (url === '/scripts/extensions/third-party/demo/index.js')
    return send(`
 import {name1} from '../../../../script.js'
 import {getContext} from '../../../extensions.js'
 import {SlashCommand} from '../../../slash-commands/SlashCommand.js'
 import {SlashCommandParser} from '../../../slash-commands/SlashCommandParser.js'
 const context=getContext()
 $(async()=>{
 window.readyOK=name1==='Alice'
 const d=$('<div><button>click</button></div>').appendTo('body')
 d.on('click.ns','button',()=>window.clicked=true)
 d.find('button:visible').click()
 SlashCommandParser.addCommandObject(SlashCommand.fromProps({name:'hello',callback:(_,v)=>name1+' '+v}))
 })`);
  if (/^\/src\/[a-zA-Z0-9_/]+\.js$/.test(url) || imports.includes(url)) {
    const f = url.startsWith('/src/') ? '../..' + url : '../../assets/st-shims' + url;
    if (fs.existsSync(f)) return send(fs.readFileSync(f));
  }
  res.writeHead(404);
  res.end();
});
server.listen(0, '127.0.0.1', async () => {
  try {
    const out = await promisify(execFile)(
      chrome,
      [
        '--headless',
        '--no-first-run',
        '--disable-background-networking',
        '--disable-gpu',
        '--user-data-dir=' + profile,
        '--dump-dom',
        '--virtual-time-budget=5000',
        'http://127.0.0.1:' + server.address().port,
      ],
      { timeout: 18000 },
    );
    assert.match(out.stdout, /<body>CSP browser passed<\/body>/);
    console.log('Chrome CSP test passed for', imports.length, 'shims');
  } finally {
    server.close();
    fs.rmSync(profile, { recursive: true, force: true, maxRetries: 4 });
  }
});
