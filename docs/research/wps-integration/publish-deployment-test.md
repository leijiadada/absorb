# `wpsjs publish` 与部署验证（P0.5 · 任务七）

- 日期：2026-12-14  
- 工程：`integrations/wps-poc`  
- 不覆盖 P0 [`FULL-REPORT.md`](./FULL-REPORT.md)

## 1. 本机矩阵

| 项 | 值 |
|----|-----|
| OS | **Windows 11 家庭版 中文版** `10.0.26300` x64 |
| WPS | **12.1.0.29690** 个人版，`D:\WPS Office\12.1.0.29690\office6\wps.exe` |
| wpsjs | **2.2.3** |
| Node | 24.x |
| 本机加载项服务 | `127.0.0.1:58890` RelayHttpServer **1.0.3**（`ksoWPSCloudSvr://`） |
| 静态托管（模拟内网） | `http://127.0.0.1:3901/`（`scripts/serve-publish.js` → `wps-addon-build`） |
| debug Vite | `http://127.0.0.1:3890/`（本轮 publish 未使用） |
| 企业版 / 信创 / macOS | **无证据** |

官方：`publish.xml` 路径适用于 WPS ≥ **12.1.0.16910**。企业策略分发未测。

## 2. 步骤结果

| 步骤 | 状态 | 证据 |
|------|------|------|
| `npm run build` / `wpsjs` 在线 build | **通过** | `wps-addon-build/ribbon.xml` 可 GET；Task Pane 静态文件随包 |
| 无人值守 `wpsjs publish` | **通过（封装）** | 官方 CLI 无 TTY 时 `inquirer` 崩溃；`scripts/wpsjs-publish-noninteractive.js` 调 `buildWithArgs({pluginType:'online'})` + `publish.js` |
| 安装（在线） | **通过** | 浏览器 `http://127.0.0.1:3901/installer/publish.html` → `WpsAddonHandleEx(...,'enable')` → 弹窗「配置成功！」；`publish.xml` `enable="enable_dev"` `url="http://127.0.0.1:3901/"` |
| 首次信任 | **通过** | 重启 Writer 后第三方加载项对话框；截图 [`p0.5-publish-first-trust.webp`](./screenshots/p0.5-publish-first-trust.webp) |
| 启动 / 重启后 Ribbon | **通过（首次安装）** | 标签 **Absorb PoC**；Task Pane `href=http://127.0.0.1:3901/ui/taskpane.html`；[`p0.5-publish-restart-ribbon.webp`](./screenshots/p0.5-publish-restart-ribbon.webp) [`p0.5-publish-taskpane-3901.webp`](./screenshots/p0.5-publish-taskpane-3901.webp) |
| Absorb 未运行 | **通过** | 侧栏桥端口填 `1` →「失败 · 无法连接 Absorb 服务…」；[`p0.5-publish-absorb-offline.webp`](./screenshots/p0.5-publish-absorb-offline.webp) |
| 卸载 / 禁用 | **通过** | `WpsAddonHandleEx(...,'disable')` → `publish.xml` `enable="false"`；完全退出 Writer 再开，**Absorb PoC 标签消失**；[`p0.5-publish-after-disable-restart.webp`](./screenshots/p0.5-publish-after-disable-restart.webp) [`publish-xml-after-disable.xml`](./screenshots/publish-xml-after-disable.xml) |
| 更新 0.1.0 → **0.1.1** | **部分** | `package.json` / 侧栏文案 bump；再 publish；`enable` + 用户点「信任并安装」后 `publish.xml` 出现 `version="0.1.1"`；**工具 → WPS 加载项** 显示在线 / 启用 / `http://127.0.0.1:3901`。但本轮重启后 **Ribbon 标签未再出现**（见 §4） |
| 内网资源不可用 | **通过（HTTP 层）** | 停止 3901 后 `GET /ribbon.xml` **无法连接**。因更新后 Ribbon 未挂上，未能截到侧栏错误页；结论：在线模式依赖托管 URL 持续可达 |
| 企业 HTTPS 内网 | **未测** | 本轮用 loopback 模拟托管 |

## 3. debug vs publish

| 模式 | Task Pane URL | 注册 |
|------|----------------|------|
| debug | `http://127.0.0.1:3890/ui/taskpane.html`（`GetUrlPath()`，ribbon 回退 3890） | `wpsjs debug` |
| publish（本轮） | `http://127.0.0.1:3901/ui/taskpane.html` | `%APPDATA%\kingsoft\wps\jsaddons\publish.xml` |

`authwebsite.xml`：`127.0.0.1` 与 `http://127.0.0.1:3901` 为 `enable`。  
`authaddin.json` 残留旧 debug 条目 `http://127.0.0.1:3889`（`isload: false`），与 3901 条目并存。

## 4. 更新后 Ribbon 未恢复（实测缺口）

禁用并重启使标签消失后：

1. 将版本改为 **0.1.1** 并重新 `publish`；  
2. `enable` 时 `58890 /deployaddons/runParams` **HTTP 超时**（等用户信任对话框）；浏览器 `enable` 仍可能提示「配置成功」；  
3. Writer 内弹出「是否信任并安装第三方 WPS 加载项 absorb-wps-poc」，地址 `http://127.0.0.1:3901/`；  
4. 同意后 `publish.xml`：

```xml
<jspluginonline version="0.1.1" debug="" url="http://127.0.0.1:3901/" install="" enable="enable_dev" type="wps" name="absorb-wps-poc"/>
```

注意：首次安装时 `install="http://127.0.0.1:3901"`，更新后 **`install` 被清空**。  
5. 管理器状态为启用，但 Ribbon **无 Absorb PoC**（[`p0.5-publish-after-update-no-ribbon.webp`](./screenshots/p0.5-publish-after-update-no-ribbon.webp)）。

**结论**：安装 + 首次启动已证；**「禁用 → 升版本 → 再启用」不能保证 Ribbon 立刻回来**。MVP 需规定：更新走「先卸载再安装」或文档化「完全退出 WPS / 清 jsaddons 缓存」。不得把「热更新 Ribbon」写成已支持。

## 5. 推荐发布流水线

1. `node scripts/wpsjs-publish-noninteractive.js "https://intranet.example.com/absorb-wps/"`（URL 必须以 `/` 结尾）。  
2. 将 `wps-addon-build/` 部署到该 URL；将 `wps-addon-publish/publish.html` 发给用户（或同样托管）。  
3. 用户浏览器打开 publish.html → 安装；Writer 内完成首次信任。  
4. 验收：安装、冷启动 Ribbon、Task Pane 同源 URL、Absorb 未启动提示、禁用后重启无标签、托管宕机时资源 失败。  
5. 更新：递增 `package.json` version；**不要假设**仅改静态文件即可热替换 Ribbon。

生产不得长期依赖 localhost Vite；须内网 HTTPS + 可被 58890 `redirect` 拉取的 `ribbon.xml`。

## 6. CI / 自动化注意

- 官方 `npx wpsjs publish -s ...` **需要 TTY**。  
- HTTP 直调 `58890 /deployaddons` 常 **503/406/超时**；成功路径是 **Chromium 打开 publish.html** 调 `WpsAddonHandleEx`（与 WPS 同源协议）。  
- `CheckPlugin`「无效」多为 58890/redirect 假阴性，**不能**作为卸载判定。

## 7. Absorb 未启动（已截图）

Task Pane `probeHealth` / `ask` 文案：无法连接桌面端或 absorb-cli、端口不正确。本地「读取选区 / 探针」仍可用，不弹系统错误。
