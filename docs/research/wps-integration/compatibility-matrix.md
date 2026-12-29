# 兼容性矩阵

## 本机锚定环境（预研执行时）

| 项 | 值 | 来源 |
|---|---|---|
| OS | Windows 10.0.26300 | `user_info` / 系统 |
| WPS 版本 | `12.1.0.29690` | HKLM/HKCU `Kingsoft\Office\6.0\Common` |
| 发行类型 | 个人版（`ProductPath` 含 `personal`） | 注册表 |
| 安装根 | `D:\WPS Office\12.1.0.29690` | `InstallRoot` |
| 架构 | x86 | `Architecture` |
| Node | v24.12.0 | `node -v` |
| npm | 11.6.2 | `npm -v` |
| wpsjs | 2.2.3 | `npm view wpsjs` / 全局安装 |
| 旧目录残留 | 另有 `12.1.0.29680` | 磁盘扫描 |

## 目标矩阵

| 环境 | 加载项机制 | 选区/全文 API | publish 部署 | 状态 |
|---|---|---|---|---|
| Windows + WPS 12.1.0.29690 个人版 | **通过**（debug + Ribbon + Task Pane） | **通过**（选区/全文/事件/ask） | debug 通过；生产 publish 未测 | **核心 P0 通过；分发待证** |
| Windows + 另一 WPS 版本（建议企业版目标用户版本） | 未测 | 未测 | 未测 | 信息不足 |
| Linux + WPS | 官方称已适配 | 未测 | 未测 | 信息不足 |
| Mac + WPS | 官方概述写 Win/Linux | — | — | **暂不假设支持** |

## 工具链注意

- `wpsjs create` 为交互式；本 PoC 由官方 `@wps-jsapi/wps` 模板拷贝改造。  
- ≥ `12.1.0.16910`：旧 oem.ini / jsplugins.xml 加载方式受限，应用 **publish.xml** 模式。  
- 不要把 Windows 个人版 debug 成功外推为 Linux/企业内网/商店分发成功。
