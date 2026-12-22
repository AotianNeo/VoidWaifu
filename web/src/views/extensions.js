import * as api from '../api.js';
import { el, store, emitState, onState, openModal, showConfirm, showToast } from '../state.js';
import { t } from '../i18n.js';
import { extensionLoader, getRuntime, syncBindings, loadSTExtensions } from '../st_compat/index.js';

let hosts;
export function ensureSTDomHosts() {
  if (hosts) return hosts;
  const columns = ['extensions_settings', 'extensions_settings2'].map(id =>
    el('div', { id, className: 'vw-st-settings-col' }));
  const menu = el('div', { id: 'extensionsMenu', className: 'vw-st-ext-menu' });
  const park = el('div', { id: 'vw-st-dom-park', hidden: true }, ...columns, menu);
  for (const provider of ['claude', 'openai', 'google']) {
    const id = 'model_' + provider + '_select';
    if (!document.getElementById(id)) park.append(el('div', {}, el('h4', {}, provider), el('select', { id })));
  }
  const quickReplies = el('div', { id: 'send_form' });
  park.append(quickReplies);
  document.body.append(park);
  hosts = { park, columns, menu, quickReplies };

  // Snapshot before direct/delegated handlers and defer until jQuery has started any slide animation.
  document.addEventListener('click', event => {
    const toggle = event.target.closest?.('.inline-drawer-toggle');
    if (!toggle?.closest('#extensions_settings, #extensions_settings2, #extensionsMenu')) return;
    const drawer = toggle.closest('.inline-drawer');
    const content = drawer?.querySelector('.inline-drawer-content');
    if (!content) return;
    const visible = () => getComputedStyle(content).display !== 'none';
    const wasOpen = visible();
    const classes = content.className;
    setTimeout(() => {
      if (event.defaultPrevented || !content.isConnected || visible() !== wasOpen ||
          classes !== content.className || content.getAnimations?.().length) return;
      const open = !wasOpen;
      const icon = toggle.querySelector('.inline-drawer-icon');
      icon?.classList.toggle('up', open);
      icon?.classList.toggle('down', !open);
      content.style.display = 'block';
      const finish = () => {
        content.classList.toggle('openDrawer', open);
        content.style.display = open ? 'block' : 'none';
      };
      if (content.animate && !matchMedia('(prefers-reduced-motion: reduce)').matches) {
        const frames = [{ height: '0px', opacity: 0 }, { height: content.scrollHeight + 'px', opacity: 1 }];
        content.animate(open ? frames : frames.reverse(), 160).onfinish = finish;
      } else finish();
    }, 0);
  }, true);
  return hosts;
}

export function mountExtensionsMenu(parent) {
  parent.append(ensureSTDomHosts().menu);
}
export function parkExtensionsMenu() {
  hosts.park.append(hosts.menu, hosts.quickReplies);
}

export function applyExtensionResources(data, plugins) {
  if (data) {
    store.extensionsEnabled = data.enabled !== false;
    store.extensions = data.extensions || [];
    store.extensionsDirs = data.dirs || { local: '', global: '' };
    for (const item of store.extensions) {
      if (item.path) store.extensionsDirs[item.type] = item.path.replace(/[/\\][^/\\]+$/, '');
    }
  }
  store.serverPlugins = plugins || data?.server_plugins || store.serverPlugins;
  emitState('extensions');
}

export async function refreshExtensions() {
  const [list, plugins] = await Promise.allSettled([api.listExtensions(), api.getServerPluginsStatus()]);
  applyExtensionResources(list.value, plugins.value);
  const error = list.reason || plugins.reason;
  if (error) showToast(error.message, 'error');
}

const badge = (label, tone = '') => el('span', { className: 'vw-ext-badge ' + tone }, label);
const actions = (...nodes) => el('div', { className: 'vw-ext-actions' }, ...nodes);
const hint = text => el('div', { className: 'vw-field-hint', textContent: text });
const heading = text => el('h2', { textContent: text });
const reloadHint = () => showToast(t('Refresh the page to fully apply changes.'), 'info');
const disabledNames = () => store.settings.extension_settings?.disabledExtensions || [];

async function run(control, task) {
  if (control.disabled) return;
  control.disabled = true;
  try {
    await task();
  } catch (error) {
    showToast(error.message, 'error');
    await refreshExtensions();
  } finally {
    control.disabled = false;
  }
}
function button(label, task, testId, primary = false) {
  const node = el('button', {
    type: 'button', className: 'vw-btn vw-btn-sm' + (primary ? ' vw-btn-primary' : ''),
    'data-testid': testId, onClick: () => run(node, task),
  }, label);
  return node;
}

async function reloadExtensions() {
  await loadSTExtensions();
  syncBindings();
  await extensionLoader.loadAllExtensions(getRuntime());
  await refreshExtensions();
  if ([...extensionLoader.activeExtensions].some(name =>
    disabledNames().includes(name) || !extensionLoader.extensionNames.includes(name))) reloadHint();
}

async function changeGit(task) {
  await task();
  await refreshExtensions();
  reloadHint();
}

async function branches(request) {
  const rows = await api.listExtensionBranches(request);
  const body = el('div', { className: 'vw-field' });
  const modal = openModal({ title: t('Branches') + ' · ' + request.extensionName, body });
  for (const row of rows) {
    const choice = button(row.name, async () => {
      await changeGit(() => api.switchExtensionBranch({ ...request, branch: row.name }));
      modal.close();
    });
    choice.disabled = row.current;
    body.append(actions(choice, badge(row.commit), hint(row.label)));
  }
}

function extensionCard(item) {
  const { folder, name, manifest = {} } = item;
  const request = { extensionName: folder, global: item.type === 'global' };
  const active = extensionLoader.activeExtensions.has(name);
  const disabled = disabledNames().includes(name);
  const error = extensionLoader.extensionLoadErrors.get(name);
  const toggle = el('input', {
    type: 'checkbox', role: 'switch', checked: !disabled, 'aria-label': name,
    'data-testid': 'ext-toggle-' + folder,
    onChange: () => run(toggle, async () => {
      const names = new Set(disabledNames());
      if (toggle.checked) names.delete(name);
      else names.add(name);
      const settings = { ...store.settings.extension_settings, disabledExtensions: [...names] };
      await api.patchSettings({ extension_settings: settings });
      store.settings.extension_settings ??= {};
      store.settings.extension_settings.disabledExtensions = settings.disabledExtensions;
      syncBindings();
      emitState('extensions');
      if (toggle.checked) await reloadExtensions();
      else if (active) reloadHint();
    }),
  });
  const title = manifest.display_name || folder;
  const home = String(manifest.homePage || manifest.homepage || '');
  const status = disabled ? t('Disabled') : error ? t('Error') : active ? t('Active') : t('Inactive');
  return el('article', { className: 'vw-ext-card' },
    actions(el('strong', { textContent: title }), manifest.version && badge(String(manifest.version)),
      badge(request.global ? t('Global') : t('Local')), toggle),
    hint([name, manifest.author].filter(Boolean).join(' · ')),
    actions(badge(status, disabled ? '' : error ? 'is-error' : active ? 'is-active' : ''),
      item.is_git && badge([item.branch, item.commit?.slice(0, 8)].filter(Boolean).join(' · ')),
      /^https?:\/\//i.test(home) && el('a', { href: home, target: '_blank', rel: 'noopener noreferrer' }, t('Homepage'))),
    !disabled && error && hint(String(error)),
    actions(item.is_git && button(t('Update'), () => changeGit(() => api.updateExtension(request))),
      item.is_git && button(t('Branches'), () => branches(request)),
      button(t('Delete'), async () => {
        if (await showConfirm({ title: t('Delete'), message: name + '?', confirmText: t('Delete'), danger: true })) {
          await changeGit(() => api.deleteExtension(request));
        }
      })));
}

function renderServer(section) {
  const { status, discovered } = store.serverPlugins;
  const { enabled, running, port, plugins, dirs, errors, recent_logs: logs } = status || {};
  const update = async task => applyExtensionResources(null, await task());
  const details = el('details', { open: section.querySelector('details')?.open },
    el('summary', null, t('Recent logs')),
    el('pre', { className: 'vw-server-plugins-logs', textContent: (logs || []).join('\n') || '—' }));
  const toggle = button(enabled ? t('Disable') : t('Enable'),
    () => update(() => api.toggleServerPlugins(!enabled)), 'server-plugins-toggle', true);
  toggle.disabled = !status;
  section.replaceChildren(
    actions(heading(t('Server Plugins') + ' · Node.js'), toggle,
      button(t('Reload Server Plugins'), () => update(api.reloadServerPlugins), 'server-plugins-reload')),
    actions(badge(!status ? '—' : enabled ? t('Enabled') : t('Disabled')),
      badge(!status ? '—' : running ? t('Running') : t('Stopped'), running ? 'is-active' : ''),
      badge(t('Port') + ' ' + (port ?? '—')), badge(t('Loaded') + ' ' + (plugins?.length || 0))),
    ...(dirs || []).map(hint),
    ...(plugins || []).map(p => el('div', { className: 'vw-ext-card' },
      el('strong', { textContent: p.name || p.id }), el('code', null, '/api/plugins/' + p.id + '/*'), hint(p.description))),
    el('strong', null, t('Discovered files')), ...(discovered?.length ? discovered : ['—']).map(hint),
    ...(errors || []).map(error => badge(error, 'is-error')), details);
}

export function createExtensionsView() {
  const { park, columns } = ensureSTDomHosts();
  const counts = badge('');
  const url = el('input', { className: 'vw-input', type: 'url', required: true, 'aria-label': 'Git URL',
    placeholder: 'https://github.com/user/st-extension', 'data-testid': 'ext-install-url' });
  const branch = el('input', { className: 'vw-input', placeholder: t('Branch'), 'aria-label': t('Branch'),
    'data-testid': 'ext-install-branch' });
  const global = el('input', { type: 'checkbox' });
  const install = button(t('Install'), async () => {
    if (!url.reportValidity()) return;
    await api.installExtension({ url: url.value.trim(), branch: branch.value.trim(), global: global.checked });
    url.value = branch.value = '';
    await reloadExtensions();
    showToast(t('Extension installed'), 'success');
  }, 'ext-install-btn', true);
  const list = el('div', { className: 'vw-ext-grid', 'data-testid': 'ext-list' });
  const server = el('section', { className: 'vw-ext-card vw-server-plugins-card', 'data-testid': 'server-plugins-section' });
  const root = el('div', { className: 'vw-extensions-page' },
    actions(el('h1', null, t('Extensions & Plugins')), counts,
      button(t('Refresh'), refreshExtensions), button(t('Reload Extensions'), reloadExtensions)),
    el('section', { className: 'vw-ext-card' }, heading(t('Install Browser Extension')),
      el('div', { className: 'vw-ext-install-bar' }, url, branch,
        el('label', { className: 'vw-toggle' }, global, t('Global')), install)),
    heading(t('Browser Extensions')), list,
    el('section', { className: 'vw-ext-card', 'data-testid': 'ext-settings-host' },
      heading(t('Extension Settings')), el('div', { className: 'vw-ext-settings-grid' }, ...columns),
      hint(t('Extensions can add settings here.'))), server);

  function render() {
    const items = store.extensions;
    const active = items.filter(item => extensionLoader.activeExtensions.has(item.name) && !disabledNames().includes(item.name));
    counts.textContent = [t('Extensions') + ' ' + items.length, t('Active') + ' ' + active.length,
      t('Server Plugins') + ' ' + (store.serverPlugins.status?.plugins?.length || 0)].join(' · ');
    install.disabled = !store.extensionsEnabled;
    list.replaceChildren(...items.map(extensionCard));
    if (!items.length) list.append(hint(store.extensionsEnabled ? t('No extensions installed') : t('Disabled')));
    const error = extensionLoader.extensionLoadErrors.get('discovery');
    if (error && !extensionLoader.extensionNames.length) list.append(hint(error));
    renderServer(server);
  }
  render();
  const off = onState('extensions', render);
  const offSettings = onState('settings', render);
  return { root, refresh: refreshExtensions, destroy() {
    off();
    offSettings();
    park.append(...columns);
  } };
}
