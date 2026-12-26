// Absorb 阅读助手 - HTML 噪声剪枝库（仅剔除 display:none / visibility:hidden / [hidden] 等
// 保守不可见节点，不碰 aria-hidden / opacity:0 / 屏外定位，避免误伤可见正文）。
// 同时支持页面隔离世界（globalThis.__absorbPrune）与 Node/CJS。

(function (factory) {
  var api = factory();
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = api; // Node/CJS
  } else {
    (typeof globalThis !== 'undefined' ? globalThis : self).__absorbPrune = api;
  }
})(function () {
  'use strict';

  // 静态 resolver：仅读内联样式，无 browsing context 时作兜底
  function inlineStyleResolver(el) {
    var s = el.style || {};
    return { display: s.display || '', visibility: s.visibility || '' };
  }

  // 浏览器 resolver：读取 computed 样式以识别 class 驱动的隐藏，不可用时回退内联
  function computedStyleResolver(el) {
    var view = el.ownerDocument && el.ownerDocument.defaultView;
    var cs = view && typeof view.getComputedStyle === 'function' ? view.getComputedStyle(el) : null;
    if (!cs) return inlineStyleResolver(el);
    return { display: cs.display || '', visibility: cs.visibility || '' };
  }

  var BUILTIN_RULES = [
    { id: 'attr-hidden', match: function (el) { return el.hasAttribute('hidden'); } },
    { id: 'inline-display-none', match: function (el) { return inlineStyleResolver(el).display === 'none'; } },
    { id: 'inline-visibility-hidden', match: function (el) { return inlineStyleResolver(el).visibility === 'hidden'; } },
    // 样式表 class 驱动的隐藏（内联规则在前便于统计来源）
    { id: 'computed-hidden', match: function (el, ctx) {
        var s = ctx.styleOf(el);
        return s.display === 'none' || s.visibility === 'hidden';
      } }
  ];

  // 组装剪枝实例；默认使用静态 resolver，浏览器环境传入 computedStyleResolver
  function initPruner(options) {
    var rules = (options && options.rules) || BUILTIN_RULES;
    var styleOf = (options && options.styleResolver) || inlineStyleResolver;
    var ctx = { styleOf: styleOf };

    function matchFirst(el) {
      for (var i = 0; i < rules.length; i++) {
        if (rules[i].match(el, ctx)) return rules[i].id;
      }
      return null;
    }

    // 剪枝 root 的不可见后代（root 自身免疫）；先序遍历命中即整棵子树移除
    function prune(root) {
      var removed = [];
      if (!root || root.nodeType !== 1) return { root: root, removed: removed };
      (function walk(el) {
        // children 快照：遍历中会移除节点
        var kids = [];
        for (var i = 0; i < el.children.length; i++) kids.push(el.children[i]);
        for (var j = 0; j < kids.length; j++) {
          var child = kids[j];
          var hit = matchFirst(child);
          if (hit) {
            removed.push({
              rule: hit,
              tag: child.tagName,
              textLen: (child.textContent || '').length
            });
            if (child.parentNode) child.parentNode.removeChild(child);
          } else {
            walk(child);
          }
        }
      })(root);
      return { root: root, removed: removed };
    }

    return { prune: prune, rules: rules };
  }

  var defaultPruner = initPruner({ styleResolver: computedStyleResolver });

  // 挂载到 doc 的离屏容器以便 getComputedStyle 识别 class 驱动的隐藏；
  // host 不设 display:none 以免影响子元素计算样式，innerHTML 赋值不执行脚本。
  function pruneHtml(html, doc) {
    if (!html) return { html: html || '', removed: [] };
    var host = doc.createElement('div');
    host.setAttribute('style',
      'position:absolute;left:-9999px;top:0;width:0;height:0;overflow:hidden;');
    host.innerHTML = html;
    (doc.body || doc.documentElement).appendChild(host);
    try {
      var r = defaultPruner.prune(host);
      return { html: host.innerHTML, removed: r.removed };
    } finally {
      if (host.parentNode) host.parentNode.removeChild(host);
    }
  }

  return {
    BUILTIN_RULES: BUILTIN_RULES,
    initPruner: initPruner,
    inlineStyleResolver: inlineStyleResolver,
    computedStyleResolver: computedStyleResolver,
    pruneRoot: function (root) { return defaultPruner.prune(root); },
    pruneHtml: pruneHtml
  };
});
