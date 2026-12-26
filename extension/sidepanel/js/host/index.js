// 宿主契约注册与校验。
const CAPABILITY_KEYS = [
  'screenshots',
  'imageAttach',
  'pageImages',
  'docCard',
  'webChips',
  'desktopGuide',
  'knowledge',
  'visual',
  'clipboardHtml',
  'documentSwitch',
  'historySync',
  'cancelIsolation'
];

let currentHost = null;

export function assertHostContract(host) {
  if (!host || typeof host !== 'object') throw new Error('Host contract: host must be an object');
  if (host.kind !== 'extension' && host.kind !== 'wps') {
    throw new Error('Host contract: kind must be extension or wps');
  }
  if (!host.capabilities || typeof host.capabilities !== 'object') {
    throw new Error('Host contract: capabilities is required');
  }
  for (const key of CAPABILITY_KEYS) {
    if (typeof host.capabilities[key] !== 'boolean') {
      throw new Error(`Host contract: capabilities.${key} must be boolean`);
    }
  }
  for (const part of ['storage', 'bridge', 'document', 'events', 'ui']) {
    if (!host[part] || typeof host[part] !== 'object') {
      throw new Error(`Host contract: ${part} is required`);
    }
  }
  for (const fn of ['get', 'set', 'remove']) {
    if (typeof host.storage[fn] !== 'function') throw new Error(`Host contract: storage.${fn} must be a function`);
  }
  for (const fn of ['query', 'probeHealth', 'baseUrl']) {
    if (typeof host.bridge[fn] !== 'function') throw new Error(`Host contract: bridge.${fn} must be a function`);
  }
  for (const fn of ['getActivePage', 'toPagePayload', 'getIdentity']) {
    if (typeof host.document[fn] !== 'function') throw new Error(`Host contract: document.${fn} must be a function`);
  }
  for (const fn of ['onQuotesAvailable', 'onAction', 'onDocumentSwitch']) {
    if (typeof host.events[fn] !== 'function') throw new Error(`Host contract: events.${fn} must be a function`);
  }
  for (const fn of ['language', 'openExternal']) {
    if (typeof host.ui[fn] !== 'function') throw new Error(`Host contract: ui.${fn} must be a function`);
  }
  return host;
}

export function setHost(host) {
  currentHost = assertHostContract(host);
}

export function getHost() {
  if (!currentHost) throw new Error('AbsorbHost not initialized');
  return currentHost;
}

export function hasHost() {
  return !!currentHost;
}
