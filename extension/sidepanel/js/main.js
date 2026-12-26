// Absorb 阅读助手 - 扩展入口
import { setHost } from './host/index.js';
import { createExtensionHost } from './host/extension-host.js';
import { setAppExtras } from './extras.js';
import { initApp } from './app.js';
import { initImageUI, renderAttachments, setImageGate } from './image.js';
import { initClipboard } from './clipboard/index.js';
import { initDesktopGuide } from './desktop-guide.js';
import { initDocCard } from './doccard.js';
import { initWebChips } from './webchips.js';
import { selectPageImages, downloadPageImages } from './page-images.js';
import { refreshPageSnapshot } from './page-context.js';
import { keepContextFrom, attachKnowledgeEntry, attachAssociations } from './knowledge.js';
import { handleFigAction, attachFigToolbar } from './figToolbar.js';
import { renderAssistantContentWithVisual, decorateMermaidWithVisual } from './visual/assistant-content.js';
import { uploadMirror, refreshRemoteIndex, loadRemoteSession, remoteOnlyStubs } from './sync.js';

function attachKnowledgeToAssistant(node, session, userMsg, assistantMsg, associations) {
  attachKnowledgeEntry(node, keepContextFrom(session, userMsg, assistantMsg));
  if (associations && associations.candidates && associations.candidates.length) {
    attachAssociations(node, associations);
  }
}

setAppExtras({
  renderAttachments,
  setImageGate,
  collectPageImages: (page, manualCount) => downloadPageImages(selectPageImages(page.images, manualCount)),
  onQuotesConsumed: (fresh) => refreshPageSnapshot(fresh.find((q) => q.pageMd)),
  attachKnowledgeToAssistant,
  renderAssistantContent: renderAssistantContentWithVisual,
  decorateMermaid: decorateMermaidWithVisual,
  handleFigAction,
  attachFigToolbar,
  uploadMirror,
  history: { refreshRemoteIndex, loadRemoteSession, remoteOnlyStubs }
});

setHost(createExtensionHost());
initClipboard();
initApp({
  initExtras: async ({ askViaComposer }) => {
    initImageUI();
    initClipboard();
    initDesktopGuide();
    initDocCard({ ask: askViaComposer });
    initWebChips({ ask: askViaComposer });
    return { setImageGate };
  }
});
