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

  // 需要剥除的活跃/外链触发标签（仅用于安全镜像计算 getComputedStyle，不改动原文档标签）
  var UNSAFE_MIRROR_TAGS = {
    SCRIPT: 1, IFRAME: 1, OBJECT: 1, EMBED: 1, AUDIO: 1, VIDEO: 1,
    SOURCE: 1, TRACK: 1, LINK: 1, META: 1, BASE: 1, IMG: 1, PICTURE: 1, SVG: 1, MATH: 1
  };
  var UNSAFE_MIRROR_ATTRS = {
    src: 1, srcset: 1, href: 1, action: 1, formaction: 1, poster: 1, data: 1, ping: 1
  };

  function parseInertHtml(html, doc) {
    if (typeof DOMParser === 'function') {
      try {
        return new DOMParser().parseFromString('<!doctype html><html><body>' + html + '</body></html>', 'text/html');
      } catch (_) { /* 回退 createHTMLDocument */ }
    }
    if (doc && doc.implementation && typeof doc.implementation.createHTMLDocument === 'function') {
      var inert = doc.implementation.createHTMLDocument('');
      inert.body.innerHTML = html;
      return inert;
    }
    return null;
  }

  // 从惰性文档构造无副作用的安全镜像树（剥除所有 on* 事件与资源加载属性/标签），
  // 保留 class/id/inline-style 与层级结构，用于挂载到宿主页读取 class 驱动的 getComputedStyle。
  function buildSafeMirror(srcEl, targetDoc, outNodes) {
    var tag = (srcEl.tagName || 'DIV').toUpperCase();
    var mirrorTag = UNSAFE_MIRROR_TAGS[tag] ? 'div' : srcEl.tagName.toLowerCase();
    var clone;
    try {
      clone = targetDoc.createElement(mirrorTag);
    } catch (_) {
      clone = targetDoc.createElement('div');
    }
    var attrs = srcEl.attributes;
    if (attrs) {
      for (var i = 0; i < attrs.length; i++) {
        var name = attrs[i].name.toLowerCase();
        if (name.indexOf('on') === 0 || UNSAFE_MIRROR_ATTRS[name]) continue;
        try { clone.setAttribute(attrs[i].name, attrs[i].value); } catch (_) {}
      }
    }
    var idx = outNodes.length;
    outNodes.push({ orig: srcEl, mirror: clone });
    for (var j = 0; j < srcEl.children.length; j++) {
      clone.appendChild(buildSafeMirror(srcEl.children[j], targetDoc, outNodes));
    }
    return clone;
  }

  // 在惰性文档中先做静态剪枝，再仅挂载无副作用的安全镜像到 doc 读取 class 隐藏样式，
  // 杜绝将未经清洗的页面 HTML 直接 innerHTML 挂载到活体 DOM 触发 onerror/网络请求。
  function pruneHtml(html, doc) {
    if (!html) return { html: html || '', removed: [] };
    var inert = parseInertHtml(html, doc);
    if (!inert || !inert.body) {
      // 极简 stub/非浏览器兜底：仅走静态规则，不挂载活体 DOM
      var fallbackHost = doc.createElement('div');
      fallbackHost.innerHTML = html;
      var staticOnly = initPruner({ styleResolver: inlineStyleResolver });
      var fr = staticOnly.prune(fallbackHost);
      return { html: fallbackHost.innerHTML, removed: fr.removed };
    }

    // 1. 静态规则先在惰性 DOM 上剪枝（[hidden] / inline display:none / visibility:hidden）
    var staticPruner = initPruner({ styleResolver: inlineStyleResolver });
    var res = staticPruner.prune(inert.body);
    var removed = res.removed.slice();

    // 2. 仅当宿主页支持 getComputedStyle 且存在容器时，用安全镜像检测 class 驱动的隐藏
    var container = doc && (doc.body || doc.documentElement);
    var view = doc && doc.defaultView;
    if (container && view && typeof view.getComputedStyle === 'function' && inert.body.children.length > 0) {
      var host = doc.createElement('div');
      host.setAttribute('style',
        'position:absolute;left:-9999px;top:0;width:0;height:0;overflow:hidden;');
      var pairs = [];
      for (var i = 0; i < inert.body.children.length; i++) {
        host.appendChild(buildSafeMirror(inert.body.children[i], doc, pairs));
      }
      container.appendChild(host);
      var toRemove = [];
      try {
        for (var k = 0; k < pairs.length; k++) {
          var cs = view.getComputedStyle(pairs[k].mirror);
          if (cs && (cs.display === 'none' || cs.visibility === 'hidden')) {
            toRemove.push(pairs[k].orig);
          }
        }
      } finally {
        if (host.parentNode) host.parentNode.removeChild(host);
      }
      // 按先序逐个移除命中的最外层子树（若父节点已移除则跳过子节点）
      for (var m = 0; m < toRemove.length; m++) {
        var node = toRemove[m];
        if (!inert.body.contains(node) || !node.parentNode) continue;
        removed.push({
          rule: 'computed-hidden',
          tag: node.tagName,
          textLen: (node.textContent || '').length
        });
        node.parentNode.removeChild(node);
      }
    }
    return { html: inert.body.innerHTML, removed: removed };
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
