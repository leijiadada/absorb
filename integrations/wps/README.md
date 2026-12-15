# Absorb × WPS Writer

正式加载项工程（MVP 骨架）。由 `integrations/wps-poc` 产品化迁入；预研文档与探针仍留在 PoC / `docs/research/wps-integration/`。

## 环境

| 项 | 说明 |
|---|---|
| OS | Windows 10/11 |
| WPS | ≥ `12.1.0.16910`（个人版已验证 `12.1.0.29690`） |
| 工具链 | Node 24+、`wpsjs@2.2.3` |

## 快速开始

```bash
cd integrations/wps
npm install
npm run build          # vite → dist/
# 仓库根目录：同步 dist → wps-addon-build，并复制到 build/bin/wps-addon
# （勿在 integrations/wps 下直接 make）
make -C ../.. pack-wps
npm run debug          # 或 wpsjs debug
```

桌面端（方案 B）会自动托管 `wps-addon-build`（偏好 `http://127.0.0.1:3901/`）。开发机也可：

```bash
set ABSORB_WPS_ADDON_DIR=d:\lj\absorb\integrations\wps\wps-addon-build
```

安装布局：将构建产物放到 exe 旁的 `wps-addon/`（`make pack-wps`）。

## Ribbon

| 按钮 | 行为 |
|---|---|
| 打开 Absorb | 创建/切换右侧 Task Pane |
| 解释选区 | 读选区 → 经桥调用 Absorb |
| 理解全文 | 读全文 → 经桥调用 Absorb |
| 开始/停止选区监听 | `WindowSelectionChange`（仅 UI，不自动请求） |
| 读取探针 | Text / WordOpenXML / 段落摘要（联调用） |

## 与 Absorb 联调

1. 启动 Absorb 桌面端（写入 `bridge.port` + `bridge.token`，并托管加载项静态资源）。
2. 打开 Task Pane：自动发现端口 → `/health` → 带 token 调 `/api/ask`。
3. 选区 / 全文映射：`context.text` / `context.pageMd`，`url=wps://document/<id>`。

## 与 wps-poc 的关系

| 目录 | 角色 |
|---|---|
| `integrations/wps/` | **产品主线**（本目录） |
| `integrations/wps-poc/` | 预研冻结区；新功能优先落本目录后再视需要回灌 |
