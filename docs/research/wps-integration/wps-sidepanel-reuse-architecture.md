# WPS 复用浏览器扩展 Sidepanel 改造方案

状态：已按评审修订并补全契约细节，待 WPS 真机验证

范围：WPS 真机验证（Phase 0）、`extension/sidepanel` 共享源码整理（Phase 1）、`integrations/wps` 宿主适配（Phase 2）

目标：WPS 复用扩展 Sidepanel，首版交付流式问答、选区引用、显式全文理解和本地历史。浏览器扩展现有行为以回归测试保护。

依据：已静态核对扩展侧栏、正式 WPS 加载项、桌面桥、会话服务、正文工具和安装产物链路。以下涉及 WebView、文档实例标识、持久化和提前取消的落地条件均以 Phase 0 为准。

---

## 1. 目标与边界

### 1.1 结论

- 共享部分覆盖对话流式、消息渲染和会话状态。宿主适配层处理存储、桥连接、文档上下文、划词与动作事件、外链和语言。
- 采用 **共享源码 + Host Contract 适配层**：扩展与 WPS 各自提供薄适配实现，共享模块不直接依赖 `chrome.*` 或 `window.Application`。
- **先验证 WPS 真机，再拆浏览器端**。Phase 0 使用现有调测页或独立最小探针，验证发布产物、正文链路、取消和本地持久化。通过第 8 节门禁后，Phase 1 拆分扩展，Phase 2 接入 WPS。
- WPS 首版仅提供本地历史。截图、图片附件、页面配图、PDF 文档卡、网页建议、桌面安装引导、知识保存、可视化和富文本粘贴均延后。
- WPS 仅读取并发送本轮明确附加的材料。普通聊天、选区引用、全文操作、历史续问分别遵守第 6 节规则。

### 1.2 明确不做

- 不修改后端 Go 服务与 HTTP/SSE 协议（`/api/ask`、`/api/cancel`、`/api/ext/sessions`、`/api/capabilities` 等）。
- WPS 首版不调用 `/api/ext/sessions` 的索引、详情或镜像接口。`wps://` 是问答 scope；镜像索引按应用和用户全量返回，WPS 调用会看到扩展镜像会话。扩展页的 `PUT` 依赖扩展 `host_permissions` 绕过 CORS；WPS 页面按普通跨源请求走预检，而桥接 `Protect` 会抢先处理所有 `OPTIONS` 并固定返回 `GET, POST, OPTIONS`（`extsync` 自身注册的 `OPTIONS .../mirror` 被遮蔽），因此 WPS 首版必须关闭 `historySync`。远端历史需单独评审跨宿主可见性、续问、跨源写入及桥接 CORS 策略。
- 不修改扩展 `manifest.json` 权限、`background/*`、`grab.js`、`pageconvert.js`、`html-pruner.js`（除非后续发现必须的纯 bug 修复，单独评审）。
- 不把 WPS 适配代码放进 `extension/`；不把扩展后台/采集脚本打包进 WPS 产物。
- 不改变扩展侧 `sidepanel.html` 的 DOM 结构与交互语义。

---

## 2. 分层架构

```mermaid
flowchart TB
  subgraph L0["L0 宿主层（两套，各自独立）"]
    WPS["WPS 宿主<br/>Ribbon 页 / Task Pane 页<br/>JSAPI / PluginStorage / 端口文件"]
    EXT["Chrome 扩展宿主<br/>sidepanel.html / Background SW<br/>chrome.tabs / storage / scripting"]
  end

  subgraph L1["L1 适配层（唯一差异面）"]
    WH["WPS Host Adapter<br/>(integrations/wps/js/host/wps-host.js)"]
    HC["Host Contract<br/>storage / bridge / document / events / ui / capabilities"]
    EH["Extension Host Adapter<br/>(extension/sidepanel/js/host/extension-host.js)"]
  end

  subgraph L2["L2 共享应用层（单源）"]
    APP["app.js<br/>初始化与事件绑定"]
    CONV["conversation.js<br/>问答流程 / SSE / ask_user"]
    ST["state.js<br/>会话 / 草稿 / 队列"]
    NET["net.js<br/>SSE / 接口 / 桥协议"]
    SYNC["sync.js<br/>历史索引与镜像"]
  end

  subgraph L3["L3 共享视图层（单源）"]
    VIEW["render.js / i18n.js / sidepanel.css / vendor<br/>可选能力按 capabilities 开关"]
  end

  BE["L4 Absorb Desktop Bridge<br/>127.0.0.1:&lt;port&gt; · token 鉴权"]

  WPS --> WH
  EXT --> EH
  WH --> HC
  EH --> HC
  HC --> APP
  APP --> CONV
  APP --> ST
  APP --> NET
  APP --> SYNC
  CONV --> VIEW
  NET --> BE
```

### 2.1 各层职责

| 层 | 组成 | 职责 | 约束 |
|---|---|---|---|
| L0 宿主层 | WPS：`js/document/reader.js`、`events.js`、`js/bridge/context.js`、`port-discovery.js`、`auth.js`、`js/host/lifecycle.js`；扩展：`manifest.json`、`background/*`、`chrome.*` | 提供各自平台的文档、存储和桥发现能力 | 复用 WPS 底座，补齐事件队列、文档身份和切换处理 |
| L1 适配层 | `Host Contract` + `extension-host.js` + `wps-host.js` | 把宿主差异收敛为统一 Promise 接口；声明 `capabilities` | 唯一允许出现 `chrome.*` / WPS 全局符号的共享层 |
| L2 共享应用层 | `app.js`、`conversation.js`、`state.js`、`net.js`、`sync.js`、`render.js`、`i18n.js`、`config.js` | 会话、流式问答、历史、渲染 | 只能通过 `getHost()` 访问宿主；不直接 import 扩展专属采集模块 |
| L3 视图资源 | `sidepanel.html`、`sidepanel.css`、`vendor/`、`visual/*`、`knowledge.js`、`figToolbar.js` | 页面结构、样式、渲染与可选功能 | 各入口装配自身能力，共享核心与 WPS 入口不静态导入扩展专属实现 |
| L4 外部服务 | Absorb Desktop Bridge | `/api/ask`（SSE）、续答、`/api/cancel`、`/api/capabilities`、`/health` | 两端沿用现有协议，`/api/ext/sessions` 仅扩展启用 |

---

## 3. Host Contract v1

### 3.1 模块入口

新增 `extension/sidepanel/js/host/index.js`：

```js
// 运行期注入当前宿主；共享模块通过 getHost() 获取
let currentHost = null;

export function setHost(host) {
  currentHost = host;
}

export function getHost() {
  if (!currentHost) throw new Error('AbsorbHost not initialized');
  return currentHost;
}
```

两个入口各自注入宿主：

```js
// extension/sidepanel/js/main.js（扩展薄入口）
import { setHost } from './host/index.js';
import { createExtensionHost } from './host/extension-host.js';
import { initApp } from './app.js';

setHost(createExtensionHost());
initApp();
```

```js
// integrations/wps/ui/taskpane-entry.js（WPS 薄入口，Vite 源码入口）
import { setHost } from '../../../extension/sidepanel/js/host/index.js';
import { createWpsHost } from '../js/host/wps-host.js';
import { initApp } from '../../../extension/sidepanel/js/app.js';

setHost(createWpsHost());
initApp();
```

### 3.2 接口定义

```ts
interface AbsorbHost {
  kind: 'extension' | 'wps';

  capabilities: {
    screenshots: boolean;    // 区域/元素/视口截图
    imageAttach: boolean;    // 上传/粘贴图片
    pageImages: boolean;     // 页面/文档配图随问发送
    docCard: boolean;        // PDF 文档卡 + /api/page/prepare
    webChips: boolean;       // 网页建议问题
    desktopGuide: boolean;   // 桌面端未安装引导
    knowledge: boolean;      // 知识保存入口/面板/关联卡片
    visual: boolean;         // :::absorb-visual 与 mermaid 渲染
    clipboardHtml: boolean;  // 富文本/图片粘贴管线
    documentSwitch: boolean; // 文档实例切换事件，扩展 false / WPS true
    historySync: boolean;    // 远端索引、详情及镜像，扩展 true / WPS false
  };

  storage: {
    // 对齐 chrome.storage.local 语义，异步
    get(keys: string | string[] | Record<string, any> | null): Promise<Record<string, any>>;
    set(items: Record<string, any>): Promise<void>;
    remove(keys: string | string[]): Promise<void>;
  };

  bridge: {
    // 返回当前桥端口与 token；不可用返回 { port: 0, token: '', hostStatus? }
    query(): Promise<{ port: number; token: string; hostStatus?: string }>;
    probeHealth(port: number, timeoutMs?: number): Promise<boolean>;
    baseUrl(port: number): string; // 扩展 localhost；WPS 127.0.0.1
  };

  document: {
    // WPS 缺省返回 null，不读活动文档。仅全文意图允许读取绑定的实例。
    // Extension 忽略 intent，保持现有「每轮读取当前页」行为。
    getActivePage(intent?: { kind: 'full'; instanceId: string }): Promise<{
      url: string;
      title: string;
      pageMd: string;
      contentStatus: string;
      documentId?: string; // 仅后端已入库文档的 ID，WPS 首版省略
      images?: any[];
    } | null>;
    // 构造发给 /api/ask 的 payload.page。
    // Extension 原样返回 page（保持现有 wire 行为与 Net.spec 断言）；
    // WPS 只返回 { url, title }（省略 pageMd/contentStatus 等冗余字段）。
    toPagePayload(page: any): { url: string; title: string; documentId?: string; [key: string]: any };
  };

  events: {
    // 有新的可消费划词/引用进入队列
    onQuotesAvailable(cb: () => void): () => void;
    // WPS 全文事件进入共享提交入口。选区事件由 WPS Host 转成引用。
    onAction(cb: (event: { id: string; action: 'understand_full'; instanceId: string }) => void): () => void;
    // 关闭最后一份文档时 to 为 null。
    onDocumentSwitch(cb: (from: string | null, to: string | null) => void): () => void;
    // 已发起提问（扩展用于隐藏 webChips）
    notifyAsked?(): void;
  };

  ui: {
    language(): string;
    openExternal(url: string): void;
    // 持久化最终失败时由共享 state 调用；Extension 不提供（保持静默降级），WPS 提供 toast 提示
    onPersistError?(message: string): void;
  };
}
```

### 3.3 两端实现对照

| 字段 | Extension Host | WPS Host |
|---|---|---|
| `storage` | 直接委托 `chrome.storage.local.get/set/remove`，错误原样透传 | 使用经 Phase 0 验证的本地持久化。同源 `localStorage` 为首选，`PluginStorage` 仅用于跨页事件。共享 `saveState` 在剥离 `pageMd` 重试后仍失败时通过 `host.ui.onPersistError` 提示，不破坏内存态 |
| `bridge.query` | `chrome.runtime.sendMessage({ type: 'get-bridge-port' })`，保持现有返回 `{port, token, hostStatus}` | `AbsorbPortDiscovery.resolve()` 成功且取得 token 后才返回桥凭证，验活和鉴权失败均视为未就绪 |
| `bridge.probeHealth` | 现有 `/health` JSON 身份校验（`service === 'absorb-agent' && ok === true`，1s 超时） | 复用 `AbsorbPortDiscovery.probeHealth`（同时接受 desktop-json 与 cli-text） |
| `bridge.baseUrl` | `http://localhost:<port>` | `http://127.0.0.1:<port>` |
| `document.getActivePage` / `toPagePayload` | `getActivePage` 忽略 `intent`，沿用 `chrome.tabs.query`、PDF 文档卡 `readyDocumentId` 和 `captureActivePage`，保留 `file://` PDF 与 `chrome-extension://` 分支；`toPagePayload` 原样返回 page（保持现有 wire 与测试断言） | 无意图返回 `null`；仅处理显式全文意图，校验目标实例后读取一次正文。`toPagePayload` 只返回 `{ url, title }`；请求映射见第 6 节 |
| `events.onQuotesAvailable` | 监听 `chrome.storage.onChanged`，仅响应 `area==='local'` 且 `changes.pendingQuotes?.newValue` | 按事件 ID 消费 Ribbon 队列，选区事件写入按文档实例隔离的待消费引用 |
| `events.onAction` | no-op | 全文事件通过初始化屏障进入共享提交入口 |
| `events.onDocumentSwitch` | no-op | 复用生命周期轮询，按文档实例检测切换、关闭和无文档状态 |
| `ui.language` | `chrome.i18n.getUILanguage()`，不可用回退 `navigator.language` | `navigator.language` |
| `ui.openExternal` | `chrome.tabs.create({ url })` | `window.open(url)` |

---

## 4. 能力矩阵

| 能力 | 扩展 | WPS MVP | 关键说明 |
|---|---|---|---|
| 流式对话 / SSE / 重试 / `ask_user` | 开启 | 开启 | 共享 `conversation.js` + `net.js` |
| 选区引用（chips） | 开启 | 开启 | 扩展右键菜单 → `pendingQuotes`；WPS Ribbon → PluginStorage → `pendingQuotes` |
| 全文/页面上下文 | 开启（抓当前页） | 仅显式全文操作 | WPS 绑定发起时的文档实例，正文经 `context.pageMd` 发送 |
| 历史会话 | 开启（本地和远端） | 仅本地 | WPS 设置 `historySync=false`，持久化本地会话、消息和草稿 |
| 截图 / 上传 / 粘贴图片 | 开启 | 关闭 | 不加载 `image.js`、`clipboard/*` |
| 页面配图随问发送 | 开启 | 关闭 | 不加载 `page-images.js` |
| PDF 文档卡 | 开启 | 关闭 | 不加载 `doccard.js`，不调用 `/api/page/prepare` |
| 网页建议 chips | 开启 | 关闭 | 不加载 `webchips.js` |
| 桌面端未安装引导 | 开启 | 关闭 | 不加载 `desktop-guide.js` |
| 知识保存 / 关联卡片 | 开启 | 关闭 | `capabilities.knowledge=false`，不渲染入口、不发请求 |
| 可视化 / mermaid | 开启 | 关闭 | `capabilities.visual=false`，按普通 Markdown 渲染 |
| 富文本/图片粘贴管线 | 开启 | 关闭 | WPS 显式将粘贴内容按纯文本插入，忽略图片 |

---

## 5. 文件改造清单

### 5.1 Phase 1：只拆浏览器扩展端（零行为变化）

| 文件 | 改动 |
|---|---|
| 新增 `extension/sidepanel/js/host/index.js` | `setHost/getHost` 单例与契约校验辅助 |
| 新增 `extension/sidepanel/js/host/extension-host.js` | 包装 `chrome.runtime/storage/tabs/i18n`、版面采集和划词通知。保持现有扩展能力，`documentSwitch=false`、`historySync=true`；`getActivePage` 忽略 `intent`，`toPagePayload` 原样返回 page |
| 新增 `extension/sidepanel/js/app.js` | 由 `main.js` 抽出的共享初始化与事件绑定；所有宿主调用改走 `getHost()`；保持初始化顺序与事件绑定顺序完全一致 |
| 修改 `extension/sidepanel/js/main.js` | 变为薄入口：注入 Extension Host + 调用 `initApp()` |
| 修改 `extension/sidepanel/js/net.js` | 桥发现、验活和 base URL 改走 `host.bridge`，覆盖提问、续答、取消、能力查询和历史接口；`callAgent` 的 `payload.page` 走 `host.document.toPagePayload(page)`。保留扩展 SSE、重试和错误分类 |
| 修改 `extension/sidepanel/js/state.js` | 所有 `chrome.storage.local` 调用替换为 `host.storage`；`consumePendingQuotes` 游标逻辑不变；配额降级行为不变；最终写入失败时调用 `host.ui.onPersistError`（扩展未提供则维持原静默降级） |
| 修改 `extension/sidepanel/js/conversation.js` | 通过 `host.document.getActivePage()` 取上下文，将采集、页面配图、知识入口和建议通知交给扩展入口装配。抽出显式提交核心 `submitRequest({ question, refQuotes, page, intent, preserveComposer })`，`submitQuestion()` 作为 composer 包装调用它；全文动作走专门入口，不触碰输入框、草稿和既有 quotes。保留 SSE、`ask_user`、停止、重试和 phase 切换；重试快照仅保存在当前面板内存 |
| 修改 `extension/sidepanel/js/render.js` | 移除知识、可视化、图表工具栏的静态依赖，通过入口装配对应的渲染和事件处理 |
| 修改 `extension/sidepanel/js/sync.js` | 统一使用 `creds.base`，确保远端索引、详情和镜像都受 `historySync` 控制 |
| 修改 `extension/sidepanel/js/i18n.js` | 将顶层语言选择改为惰性/显式初始化（如 `initI18n(lang)`）：无宿主注入时回退 `navigator.language` / `zh-CN`，保证测试直接导入不抛错；宿主注入后再按 `host.ui.language()` 选表，保留扩展语言探测及既有回退行为 |
| 扩展专属模块 | `image.js`、`clipboard/*`、`desktop-guide.js`、`doccard.js`、`webchips.js`、`page-context.js`、`page-images.js`、`knowledge.js`、`visual/*`、`figToolbar.js` 由扩展入口或 Extension Host 装配，保持原初始化顺序 |
| `extension/sidepanel/sidepanel.html` | 基本不改；DOM id/class 全部保留 |

Phase 1 的提交仅拆扩展边界。Phase 0 验证使用的调测页或独立探针按第 8 节管理。

### 5.2 Phase 2：WPS 适配

| 文件 | 改动 |
|---|---|
| 新增 `integrations/wps/js/host/wps-host.js` | `createWpsHost()`：实现 `storage/bridge/document/events/ui/capabilities`；`getActivePage` 无全文意图返回 `null`，`toPagePayload` 只返回 `{ url, title }`，`ui.onPersistError` 提示保存失败；依赖页面已加载的 WPS 底座全局模块 |
| 新增 `integrations/wps/ui/taskpane-entry.js` | WPS 入口：`setHost(createWpsHost()); initApp();` |
| 替换 `integrations/wps/ui/taskpane.html` | 复用 Sidepanel 页面结构，改为加载 WPS 底座脚本 + WPS 入口 |
| 修改 `integrations/wps/vite.config.js` | 将 Task Pane 作为独立构建入口，输出 WPS 依赖图和显式列出的静态资源，生成 `dist/ui/taskpane.html`；Ribbon 根入口 `index.html`、`main.js`、`ribbon.xml`、`manifest.xml`、`images/` 与经典 `js/` 保持原样复制，不被 Vite 改写 |
| 修改 `integrations/wps/js/bridge/context.js`、`js/ribbon.js` | 将单槽替换为有界事件队列。点击时捕获选区，全文事件只携带文档实例及动作元数据 |
| 修改 `integrations/wps/js/document/reader.js`、`js/document/events.js`、`js/host/lifecycle.js` | 按 Phase 0 验证的宿主信号识别文档和打开实例。由生命周期统一处理切换及归属，替换当前 `WindowActivate` 和面板轮询各自清理共享状态的逻辑 |
| 退役旧页（验证通过后） | `integrations/wps/js/taskpane.js` 不再加载；`js/bridge/absorb-client.js` 不再被 Task Pane 使用；`ui/taskpane.html` 由生成页替换 |
| 发布路径 | `taskPaneUrl()` 继续指向 `ui/taskpane.html`，桥发现和鉴权继续复用现有底座 |

### 5.3 WPS 构建产物布局

```text
dist/  （打包时复制到 wps-addon-build）
├─ index.html / main.js / manifest.xml / ribbon.xml / images/
├─ js/              Ribbon 和 Task Pane 所需的 WPS 经典脚本
├─ assets/          Task Pane 入口、共享依赖和样式的 Vite 输出
├─ icons/           Artwork.png 等实际引用的静态资产
├─ vendor/          Markdown、净化和代码高亮所需资源
└─ ui/taskpane.html
```

将共享 HTML 结构作为 Task Pane 模板，显式装配 WPS 所需的样式、脚本与资源。先加载 WPS 底座经典脚本，再加载构建后的 Task Pane 入口。资源使用相对路径，验证调试、静态托管和正式安装包均指向同一套构建入口；`dist/ui/taskpane.html` 的样式/脚本/资源路径按 `ui/` 层级分别核对 `3890`、`3901`/动态端口与安装包目录。构建必须保留 Ribbon 根入口 `index.html`、`main.js`、`ribbon.xml`、`manifest.xml`、`images/` 与经典 `js/` 原样不被 Vite 改写。模块格式以 Phase 0 真机结果为准，必要时将 WPS 入口打包成 IIFE。

当前 `npm run dev`、`wpsjs debug` 和桌面静态托管分别验证，以 Writer 实际加载的 URL、资源和产物根目录为准。`make pack-wps` 会将 Vite 的 `dist` 复制到 `wps-addon-build` 和安装布局。桌面静态服务偏好端口 3901，被占用时会选动态端口。端口变化可能同时影响已注册加载项地址和同源本地历史，正式发布需在 Phase 0 验证稳定来源或明确迁移行为。桌面退出会停止它托管的资源，冷启动页能否打开和已打开面板能否提示桥离线须分别验证。

[WPS 工程说明](../../../integrations/wps/README.md) · [打包脚本](../../../scripts/pack-wps.ps1) · [桌面静态服务](../../../internal/wpsaddon/static.go)

检查源依赖图、包内文件清单和真机加载记录。WPS 产物排除扩展入口、后台、采集脚本和首版关闭的可选模块及其专属资源。

---

## 6. WPS 数据流与交互语义

### 6.1 启动和本地历史

1. 加载本地历史，与当前文档身份核对后恢复匹配的工作状态和草稿，再开始消费 Ribbon 队列。关闭 Task Pane 时停止轮询并解除订阅。
2. 本地状态使用独立的 WPS 键。历史列表可查看全部本地记录。继续文档会话前核对来源，同一打开实例可直接继续，重开已保存文档可按稳定文档键核对。未保存文档的旧实例、当前无文档或归属无法确认时，该记录仅供查看。普通聊天会话恢复后仍遵守正文发送规则。
3. 保存失败时保留已有持久化记录和当前内存状态，提示本次改动尚未保存。实现上沿用共享 `saveState` 的剥离 `pageMd` 重试，最终失败时调用 `host.ui.onPersistError`（扩展未提供，维持静默降级；WPS 提供 toast 提示）。记录同一发布来源下重启恢复的实测结果。若 `localStorage` 不满足要求，Phase 0 需验证替代的本地持久化方案。`PluginStorage` 用于 Ribbon 和 Task Pane 传递事件。
4. 历史、草稿及队列可保存必要的消息、引用文本和文档标识。原始采集的全文不写入 WPS 本地历史或事件队列。首版关闭 `historySync`，初始化、打开历史、恢复详情和回答收尾均不得调用镜像接口。续问沿用桌面问答服务已有会话语义。

本地历史是 WPS 面板的展示和恢复机制。已提交的正文和引用仍按后端既有行为参与问答。沿用 `sessionId` 时，后端可继承最近的页面 scope、重申既有引用、从页面缓存取正文。第 6.2 节规定客户端当轮读取与上传，用户需要独立上下文时从新会话发起。

### 6.2 正文上传规则

| 用户操作 | 本轮读取与发送 |
|---|---|
| 普通聊天 | 发送问题及当前会话所需的 `sessionId`。不读取活动文档，不自动附加文档元数据、选区或全文 |
| Ribbon「解释选区」 | 点击时保存选区快照并插入引用 chip。用户提交时只发送本轮保留的引用文字、必要的来源标识和问题，不读取全文 |
| Ribbon「理解全文」 | 用户点击即授权本次读取与发送目标文档正文。Task Pane 校验文档实例后读取一次，通过专门的提交入口发送默认问题，保留原输入草稿和已有引用，不把它们混入该请求 |
| 历史续问、`ask_user` 续答和手动重试 | 不重新读取活动文档。历史续问只发送新输入和本轮显式选择的材料。对全文请求重试时，仅可复用当前面板内仍有效的原请求快照。快照失效时由用户重新发起全文操作 |

全文动作经共享提交核心 `submitRequest({ ..., preserveComposer: true })` 发送，不读取或清空输入框、草稿和既有 quotes；`submitQuestion()` 作为 composer 包装调用它。重试快照仅保存在当前面板内存，文档切换时同步失效并移除旧重试入口。

WPS 全文请求将正文放在 `context.pageMd`，将来源标识放在 `context.url`，`page` 由 `host.document.toPagePayload(page)` 收敛为 `{ url, title }`（扩展保持原样返回，避免影响现有 wire 与 Net.spec 断言）。WPS 本地文档身份可进入 `wps://document/<document-key>`，请求省略 `page.documentId`。后端用该字段识别已入库文档，非空会跳过页面缓存并走文档库查找。使用 `context.pageMd` 进入现有页面缓存和 `read_page` 链路。全文读失败、正文为空或目标文档变化时提示用户，结束本次动作。

按当前实现，页面正文缓存上限 30,000 个 Unicode 码点（截断尾标另追加 7 个码点，实际最多 30,007 码点），提示词和 `read_page` 单节各最多 6,000 个；`search_document` 页级读取单次预算同为 6,000（首版 WPS 的 `pageMd` 路径不涉及）。现有 WPS 宽松 Markdown 转换只处理段落等纯文本格式。没有 Markdown 标题的文档会整体作为一节，原样复用时 6,000 字之后的正文可能已经入缓存却仍然读不到。Phase 0 用带标题及无标题的两类文档核对可读范围。若首版要在缓存上限内触达后段，需在 WPS 侧保留标题并给过长或无标题的段落组补充分段标题。否则按实际可读上限标记 `partial`，在发送前告知覆盖范围。首版沿用当前页面缓存上限。

[页面缓存截断](../../../tool/pageretriever/pageextract.go) · [按节读取](../../../tool/read_page/read_page.go) · [WPS 文档读取](../../../integrations/wps/js/document/reader.js)

### 6.3 Ribbon 事件

- Ribbon 在打开或聚焦 Task Pane 前捕获点击时的文档实例和选区。空选区直接提示。选区事件包含点击时的文字快照和来源标识，长选区按真机实测容量设定上限，超限明确提示。全文事件只携带目标实例和动作元数据。
- 由 Ribbon 作为动作队列生产者，Task Pane 作为对应宿主实例的消费者。每条事件包含唯一事件 ID、发布顺序、动作和文档实例 ID。使用 `PluginStorage` 中的有界队列与独立消费确认，版本号仅作轮询通知。同一轮询间隔内的连续动作按发布顺序处理，队列满时提示并拒收新动作。
- 选区事件在对应文档仍活动时进入引用队列，按事件 ID 去重。引用入队成功后确认事件，调测日志和独立的选区预览不驱动引用消费。处理失败时保留待重试事件，重开面板时按已确认位置恢复。流式期间选区仍可排队，流结束后再落入输入框。
- 全文事件校验实例后由提交入口接收。读取前后均核对归属，切换后丢弃未提交材料和动作。已有提交或流式请求时，全文操作显示忙碌提示并结束本次动作，避免稍后自动发送。以事件 ID 防止轮询重放，面板重开后不自动补发状态不明的全文请求。

### 6.4 文档身份与切换

- 保存文件使用稳定文档键，打开实例使用独立的运行期 ID。Phase 0 必须验证 Ribbon 和 Task Pane 能一致分辨同名、同路径双开、未保存和另存为。当前 `buildDocIdHint` 基于路径和名称，无法作为独立实例 ID。身份无法确认时拒绝自动执行事件或续接文档会话，保留历史查看。
- 从 A 切换到 B、关闭最后一份文档、同路径窗口切换都走同一流程。先使旧提交和事件消费失效，阻止迟到的 SSE、引用或落盘回调进入新文档的会话或界面。后端先发 `session` 帧，再组装并登记任务，因此拿到 ID 后首次取消仍可能返回 `canceled:false`。现有扩展取消也未检查该结果。
- WPS 对已发出的旧请求使用绑定的会话 ID 取消，在有界窗口内保留旧连接的控制帧处理，并按取消响应和结束帧判断结果。如果先收到 `session` 帧后首次取消未命中，可在旧请求仍在途时有限重试。取消窗口内禁止复用旧 `sessionId` 发起新请求，避免会话级取消误伤新一轮。只有后端确认才显示已请求停止后端任务。超时后停止本地等待，标记后端取消未确认。Phase 0 验证早期取消与已开始生成的取消。
- 随后清理旧实例的当前会话指针、未发送草稿、引用及延迟写入，更新持久化的当前状态。已保存消息保留在本地历史。事件队列仅终止已失效实例的动作，保留仍指向新活动文档的有效动作。真机检查 A→B→A 时旧草稿和过期动作不会自动重现。

[WPS 文档事件](../../../integrations/wps/js/document/events.js) · [任务登记与取消](../../../internal/chat/handler.go) · [现有侧栏取消请求](../../../extension/sidepanel/js/net.js)

---

## 7. 扩展回归与产物检查

- 扩展入口保留现有 DOM、入口路径、权限、后台和采集链路。先迁移存储与桥连接，再拆文档采集与可选模块。各步骤单独提交，保存基线及回归结果。
- 宿主注入完成后再执行语言探测、DOM 初始化和宿主订阅。`i18n` 在无宿主注入时保持可用（回退 `navigator.language` / `zh-CN`），宿主注入后再按 `host.ui.language()` 选表，确保直接导入共享模块的测试不抛错。保留 `waitForInit`、草稿和划词消费顺序以及 `panelReady` 的现有屏障。能力和远端索引刷新继续使用扩展现有的异步时序。
- `Net.spec.ts` 等直接导入共享模块的测试，通过测试装配注入 Host，保留桥消息、URL、鉴权、错误分类、SSE、重试和 payload 断言。补充扩展的 PDF、`file://`、非网页分支及存储配额回退验证。
- 共享核心不得出现直接宿主调用，扩展专属实现只由扩展入口或适配层装配。分别检查 WPS 依赖图、打包文件、启动加载记录和请求记录。WPS 历史抽屉、会话恢复及流式收尾均验证无 `/api/ext/sessions` 请求。
- 运行 `make test-web`、`make test-visual`、`make test-go`、`make test-extension-e2e`。扩展 E2E 重点覆盖流式/取消、右键多划词、草稿恢复、PDF、网页建议、图像和粘贴、知识、可视化、历史、Service Worker 重启与 XSS。对扩展和 WPS 分别验证安装产物。

---

## 8. 分阶段实施与验收

### Phase 0：先做 WPS 真机验证

使用现有调测页或独立最小探针。允许为验证准备可撤销的探针，先记录结果，再开始扩展拆分。记录 WPS Writer 版本、安装来源、启动地址、打包方式、测试样本和每项结果。

| 必过项目 | 验证标准 |
|---|---|
| 入口与发布 | 在目标 Writer 上验证调试、静态托管和正式安装产物，记录实际来源、入口与模块格式。覆盖首次安装、重启、升级、首选静态端口被占用。既有 PoC 升级后 Ribbon 消失的问题需在目标发布路径复验 |
| 桥和取消 | 从真实 Task Pane 发起 SSE。分别在收到会话帧前后和生成阶段取消，核对后端取消响应与任务状态。区分静态页冷启动不可访问、已打开面板桥离线、桥端口变化和缺少 token |
| 正文链路 | 对照实际请求检查普通提问和选区请求未携带全文，全文请求省略 `page.documentId`。用带标题及无标题的文档，在第 6,000 个码点后及超过 30,000 个码点处分别放置独有事实，核对实际工具返回、可读范围和 `partial` |
| 本地持久化 | 使用目标发布来源，验证关闭面板、退出并重启 WPS 后本地会话可恢复，以及存储满时明确提示且旧记录可读。记录调试与正式来源的存储隔离结果 |
| Ribbon 与切换 | 实测 PluginStorage 跨页读取、长选区容量、一次轮询内连续点击、面板未就绪期间的动作，以及同名窗口、另存为、切换和关闭文档。确认能为目标文档实例建立稳定身份 |

任一项未达标时先修正方案或探针并复验。Phase 0 不以远端镜像写入为首版依赖。正式验收在 Phase 2 用完整产物重跑上述场景。

### Phase 1：拆分扩展

先记录现有单测和 E2E 基线，按第 5.1 节迁移宿主边界。每次迁移保留扩展行为，测试装配可以调整，行为断言保持。完成第 7 节构建和回归门禁后进入 Phase 2。

### Phase 2：接入 WPS

交付 WPS Host、Task Pane 构建入口、Ribbon 事件队列、本地会话状态和文档切换处理。用 `make pack-wps` 验证实际安装包，重跑 Phase 0，并补以下端到端验收。

- 初次打开、连续划词、空选区、长选区超限、合规全文请求、忙碌时点击全文都有确定反馈。全文动作不吞草稿或混入选区。
- 在正文采集、首次收到 `sessionId` 前后、流式与草稿防抖期间分别切换文档。后端旧请求可取消，旧回调和草稿不会落入新会话，新文档动作仍可消费。
- 重启后能查看 WPS 本地历史，符合来源条件的历史可续问。远端历史无网络请求，旧会话不会从扩展镜像索引进入 WPS。
- 关闭的浏览器专属能力无界面入口、无模块加载、无关联请求。WPS 粘贴为纯文本，扩展回归仍通过。
- 保留旧调测页至完整 WPS 验收通过，再移除旧加载引用。WPS 发布回滚以已验证的上一版本产物为准。

### 后续范围

远端历史需另定宿主归属和跨宿主互见规则，实测跨源 `PUT`、索引筛选、详情恢复和续问。图片、知识、可视化及进一步的长文档提取处理按需单独评审。
