// WPS Task Pane 入口：注入 WPS 宿主并启动共享 UI。
import { setHost } from '../../../extension/sidepanel/js/host/index.js';
import { createWpsHost } from '../js/host/wps-host.js';
import { initApp } from '../../../extension/sidepanel/js/app.js';
import { showToast } from '../../../extension/sidepanel/js/render.js';
import { t } from '../../../extension/sidepanel/js/i18n.js';

function initPlainTextPaste() {
  const input = document.getElementById('questionInput');
  if (!input) return;
  input.addEventListener('paste', (event) => {
    const data = event.clipboardData;
    if (!data) return;
    event.preventDefault();
    const text = data.getData('text/plain');
    if (!text) return;
    const selection = window.getSelection();
    if (!selection || !selection.rangeCount || !input.contains(selection.anchorNode)) {
      input.appendChild(document.createTextNode(text));
    } else {
      const range = selection.getRangeAt(0);
      range.deleteContents();
      const node = document.createTextNode(text);
      range.insertNode(node);
      range.setStartAfter(node);
      range.collapse(true);
      selection.removeAllRanges();
      selection.addRange(range);
    }
    input.dispatchEvent(new InputEvent('input', { bubbles: true }));
  });
}

setHost(createWpsHost({
  storagePrefix: new URLSearchParams(window.location.search).get('host') === 'pdf' ? 'absorb-wps-pdf.' : undefined,
  onPersistError(message) {
    showToast({
      text: message || t('wps.fullDocumentFailed'),
      variant: 'warn'
    });
  }
}));
const questionInput = document.getElementById('questionInput');
if (questionInput) questionInput.dataset.i18nPlaceholder = 'wps.selectionPlaceholder';
initPlainTextPaste();
initApp();
