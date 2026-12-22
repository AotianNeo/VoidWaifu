import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { parse as parseQuery } from 'node:querystring';
import { STATUS_CODES } from 'node:http';

const token = process.env.VW_HOST_TOKEN;
if (!token) throw new Error('Missing plugin host token');
delete process.env.VW_HOST_TOKEN;
const dirs = JSON.parse(process.env.VW_PLUGINS_DIRS);
const plugins = [], errors = [], hooks = [];
const routers = new Map();

function compile(pattern, prefix) {
    if (pattern instanceof RegExp) return url => pattern.exec(url);
    const keys = [];
    const source = pattern.replace(/\/$/, '').split('/').map(part => {
        if (part.startsWith(':') || part.startsWith('*')) {
            keys.push(part.slice(1) || String(keys.length));
            return part[0] === '*' ? '(.*)' : '([^/]+)';
        }
        return part.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    }).join('/');
    const re = new RegExp('^' + source + (prefix ? '(?=/|$)' : '/?$'), 'i');
    return url => {
        const match = re.exec(url);
        if (match) match.params = Object.fromEntries(keys.map((key, i) => [key, decodeURIComponent(match[i+1])]));
        return match;
    };
}

// A router is itself middleware. Mounted handlers see the remaining URL.
function Router() {
    const stack = [];
    function router(req, res, done) {
        let index = 0;
        function next(error) {
            if (res.writableEnded) return;
            while (index < stack.length) {
                const { method, match, handler } = stack[index++];
                if (Boolean(error) !== (handler.length === 4)) continue;
                if (method !== 'USE' && method !== 'ALL' && method !== req.method &&
                    !(method === 'GET' && req.method === 'HEAD')) continue;
                let found;
                try { found = match(req.path); } catch (err) { return next(err); }
                if (!found) continue;
                const { params, url, baseUrl } = req;
                req.params = { ...params, ...found.params };
                if (method === 'USE') {
                    req.baseUrl += found[0];
                    req.url = url.slice(found[0].length);
                    if (!req.url.startsWith('/')) req.url = '/' + req.url;
                }
                let called = false;
                function resume(err) {
                    if (called) return;
                    called = true;
                    Object.assign(req, { params, url, baseUrl });
                    return next(err);
                }
                try {
                    const args = error ? [error, req, res, resume] : [req, res, resume];
                    return Promise.resolve(handler(...args)).catch(resume);
                } catch (err) { return resume(err); }
            }
            return done(error);
        }
        return next();
    }
    router.Router = Router;
    router.stack = stack;
    router.handle = router;
    for (const method of ['get','post','put','patch','delete','head','options','all','use']) {
        router[method] = (...args) => {
            const patterns = typeof args[0] === 'function' ? ['/'] : [args.shift()].flat();
            for (const pattern of patterns) {
                const match = compile(pattern, method === 'use');
                for (const handler of args.flat(Infinity)) {
                    if (typeof handler !== 'function') throw new TypeError('Expected middleware');
                    stack.push({ method: method.toUpperCase(), match, handler });
                }
            }
            return router;
        };
    }
    return router;
}

const mime = { json:'application/json', html:'text/html', text:'text/plain', txt:'text/plain',
    js:'application/javascript', css:'text/css', png:'image/png', jpg:'image/jpeg', svg:'image/svg+xml' };

function response(res) {
    res.status = code => { res.statusCode = code; return res; };
    res.locals = {};
    res.header = res.set = (key, value) => {
        if (typeof key === 'string') res.setHeader(key, value);
        else for (const [k,v] of Object.entries(key)) res.setHeader(k,v);
        return res;
    };
    res.type = type => res.set('Content-Type', mime[type.replace(/^\./,'')] || type);
    res.json = value => res.type('application/json; charset=utf-8').end(JSON.stringify(value));
    res.send = value => {
        const binary = Buffer.isBuffer(value);
        if (!binary && value != null && typeof value !== 'string') return res.json(value);
        if (!res.hasHeader('Content-Type')) res.type(binary ? 'application/octet-stream' : 'text/html; charset=utf-8');
        return res.end(value ?? '');
    };
    res.sendStatus = code => res.status(code).type('text').send(STATUS_CODES[code] || String(code));
    res.redirect = (code, location) => {
        if (location === undefined) { location = code; code = 302; }
        return res.set('Location', location).sendStatus(code);
    };
    return res;
}

async function body(req) {
    const chunks = [];
    let size = 0;
    for await (const chunk of req) {
        size += chunk.length;
        if (size > 64 * 1024 * 1024) throw Object.assign(new Error('Body too large'), { status:413 });
        chunks.push(chunk);
    }
    if (!size) return undefined;
    const data = Buffer.concat(chunks);
    const type = (req.headers['content-type'] || '').split(';')[0].trim().toLowerCase();
    if (type === 'application/json' || type.endsWith('+json')) return JSON.parse(data.toString());
    if (type === 'application/x-www-form-urlencoded') return parseQuery(data.toString());
    return type.startsWith('text/') ? data.toString() : data;
}

function entryPoint(dir, entry) {
    const file = path.join(dir, entry.name);
    if (entry.isFile() && /\.[cm]?js$/.test(file)) return file;
    if (!entry.isDirectory()) return;
    const names = ['index.js','index.cjs','index.mjs'];
    const pkg = path.join(file,'package.json');
    if (fs.existsSync(pkg)) {
        const { main } = JSON.parse(fs.readFileSync(pkg,'utf8'));
        if (typeof main === 'string') names.unshift(main);
    }
    for (const name of names) {
        const candidate = path.resolve(file,name);
        if (candidate.startsWith(file + path.sep) && fs.lstatSync(candidate,{throwIfNoEntry:false})?.isFile()
            && fs.realpathSync(candidate).startsWith(fs.realpathSync(file) + path.sep)) return candidate;
    }
}

async function load(file) {
    const plugin = await import(pathToFileURL(file));
    const info = plugin.info || plugin.default?.info;
    const init = plugin.init || plugin.default?.init;
    if (typeof info?.id !== 'string' || !/^[a-z0-9_-]+$/.test(info.id) ||
        typeof info.name !== 'string' || typeof info.description !== 'string' ||
        typeof init !== 'function') throw new Error('Invalid plugin info or init');
    const { id, name, description } = info;
    if (routers.has(id)) throw new Error('Duplicate plugin ' + id);
    const router = Router();
    await init(router);
    routers.set(id, router);
    plugins.push({ id, name, description, path:file });
    const exit = plugin.exit || plugin.default?.exit;
    if (typeof exit === 'function') hooks.push(exit);
}

const server = http.createServer(async (req, res) => {
    response(res);
    if (req.headers['x-voidwaifu-plugin-token'] !== token) return res.sendStatus(403);
    delete req.headers['x-voidwaifu-plugin-token'];
    if (req.url === '/__vw_internal/status' && req.method === 'GET') return res.json({plugins, errors});
    if (req.url === '/__vw_internal/shutdown' && req.method === 'POST') {
        res.json({ok:true});
        return shutdown();
    }
    const match = /^\/api\/plugins\/([a-z0-9_-]+)(?=\/|\?|$)/.exec(req.url);
    const router = match && routers.get(match[1]);
    if (!router) return res.sendStatus(404);
    req.originalUrl = req.url;
    req.baseUrl = match[0];
    req.url = req.url.slice(match[0].length);
    if (!req.url.startsWith('/')) req.url = '/' + req.url;
    Object.defineProperty(req,'path',{ configurable:true, get() { return this.url.split('?')[0]; } });
    req.params = {};
    req.query = parseQuery(req.url.split(/\?(.*)/s)[1] || '');
    req.get = req.header = name => req.headers[name.toLowerCase()];
    try { req.body = await body(req); } catch (err) { return res.sendStatus(err.status || 400); }
    return router(req, res, err => {
        if (res.headersSent) return res.end();
        if (err) console.error(err);
        res.sendStatus(err ? 500 : 404);
    });
});

let stopping = false;
async function shutdown() {
    if (stopping) return;
    stopping = true;
    server.close();
    await Promise.allSettled(hooks.map(async fn => fn()));
    process.exit(0);
}
process.on('SIGTERM',shutdown);
process.on('SIGINT',shutdown);
for (const dir of dirs) {
    let entries;
    try { entries = fs.readdirSync(dir,{withFileTypes:true}); }
    catch (err) { if (err.code !== 'ENOENT') errors.push(err.message); continue; }
    for (const entry of entries) {
        try {
            const file = entryPoint(path.resolve(dir),entry);
            if (file) await load(file);
        } catch (err) { errors.push(entry.name + ': ' + err.message); }
    }
}
server.listen(Number(process.env.VW_PORT || 0),'127.0.0.1',() => {
    console.log(JSON.stringify({ready:true,port:server.address().port,plugins,errors}));
});
