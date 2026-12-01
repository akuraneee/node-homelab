import {setupActions, watchRun} from './actions.js';
import {updateOverview} from './overview.js';
import {showTerminal} from './terminal.js';
import {byID, notice, text} from './shared.js';

let credentials;
let currentView;
let stopRun;
let previousPath;

function reportError(error) {
  notice(byID('app-error'), error.message);
}

async function api(path, {method = 'GET', body} = {}) {
  const headers = {};
  if (method !== 'GET') headers['X-CSRF-Token'] = credentials?.csrf;
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  let response;
  try {
    response = await fetch(path, {method, headers, body: body === undefined ? undefined : JSON.stringify(body)});
  } catch {
    throw new Error('Could not reach the dashboard. Try again.');
  }
  if (response.status === 401) {
    window.location.reload();
    throw new Error('Sign in to continue.');
  }
  if (!response.ok) {
    const payload = await response.json().catch(() => ({}));
    throw new Error(payload.error || 'The dashboard could not complete the request.');
  }
  return response.headers.get('Content-Type')?.includes('application/json') ? response.json() : null;
}

let listRequest;
let listPending = false;
async function refreshLists() {
  if (!['overview', 'scripts'].includes(currentView)) return;
  if (listRequest) {
    listPending = true;
    return;
  }
  const view = currentView;
  listRequest = Promise.all([
    api('/api/actions'),
    view === 'scripts' ? api('/api/runs') : Promise.resolve(null),
  ]);
  try {
    const [actions, runs] = await listRequest;
    lists.actions(actions);
    if (runs) lists.history(runs);
  } catch (error) {
    if (currentView === view) reportError(error);
  } finally {
    listRequest = undefined;
    if (listPending) {
      listPending = false;
      refreshLists();
    }
  }
}

let metricsRequest;
async function refreshMetrics() {
  if (metricsRequest) return;
  metricsRequest = api('/api/metrics');
  try {
    updateOverview(await metricsRequest);
  } catch (error) {
    reportError(error);
  } finally {
    metricsRequest = undefined;
  }
}

function navigate(path) {
  if (location.pathname === path) return;
  history.pushState({}, '', path);
  showPage(true);
}

const lists = setupActions(api, navigate, refreshLists, reportError);

function showPage(moveFocus = false) {
  const path = location.pathname;
  if (path === previousPath) return;
  previousPath = path;
  const isRun = path.startsWith('/scripts/runs/');
  currentView = isRun ? 'run' : ({'/': 'overview', '/scripts': 'scripts', '/terminal': 'terminal'})[path] || 'overview';
  const navPath = isRun ? '/scripts' : path;
  for (const id of ['overview', 'scripts', 'run', 'terminal']) byID(id).hidden = id !== currentView;
  document.querySelectorAll('.tabs a').forEach((link) => {
    if (link.pathname === navPath) link.setAttribute('aria-current', 'page');
    else link.removeAttribute('aria-current');
  });
  notice(byID('app-error'), '');
  stopRun?.();
  stopRun = isRun ? watchRun(path.split('/').at(-1), api) : undefined;
  showTerminal(currentView === 'terminal');
  document.title = (isRun ? 'Run details' : byID(currentView + '-title').textContent) + ' · Home Server';
  if (moveFocus) {
    window.scrollTo(0, 0);
    byID('main').focus();
  }
  refreshLists();
}

document.addEventListener('click', (event) => {
  const link = event.target.closest('a[data-route]');
  if (!link || event.defaultPrevented || event.button !== 0 || event.ctrlKey || event.metaKey ||
    event.altKey || event.shiftKey || link.origin !== location.origin) return;
  event.preventDefault();
  navigate(link.pathname);
});
window.addEventListener('popstate', () => showPage(true));
byID('logout').addEventListener('click', async () => {
  try {
    await api('/api/logout', {method: 'POST'});
    window.location.reload();
  } catch (error) {
    reportError(error);
  }
});
byID('refresh-metrics').addEventListener('click', async (event) => {
  const button = event.currentTarget;
  button.disabled = true;
  try {
    await api('/api/metrics/refresh', {method: 'POST'});
    setTimeout(() => {
      button.disabled = false;
      refreshMetrics();
    }, 750);
  } catch (error) {
    button.disabled = false;
    reportError(error);
  }
});

try {
  credentials = await api('/api/session');
  text(byID('brand-host'), credentials.host);
  text(byID('overview-host'), credentials.host);
  text(byID('terminal-host'), credentials.user + '@' + credentials.host);
  showPage();
  refreshMetrics();
  setInterval(() => {
    refreshMetrics();
    refreshLists();
  }, 5000);
} catch (error) {
  reportError(error);
}
