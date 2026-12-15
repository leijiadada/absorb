# 可行性评估报告

## 最终结论：**CONDITIONAL GO**（更接近 GO）

P0 核心链路已在本机闭环：

1. WPS 加载项 Ribbon + Task Pane（人工截图）  
2. 选区/全文读取（Task Pane + COM）  
3. 选区监听开启（UI）  
4. Absorb `/api/ask` 接受 `wps://` + `pageMd` + 选区并返回 SSE（`ask-poc-result.md`）

仍保持 **CONDITIONAL** 而非无条件 GO，因为：生产 `publish`、多版本矩阵、以及 Task Pane 内一键点「解释选区 → Absorb」的端到端 UI 操作尚未用截图钉死（HTTP 契约已证）。现有扩展 UI 仍不能直接嵌入。

---

## 十二问答复

1. **WPS 加载项是否适合作为正式集成入口？**  
   **适合作为候选入口（CONDITIONAL）**。官方机制完整（Web 加载项 + Ribbon + Task Pane + JS API），与 Absorb「侧栏阅读」产品形态匹配。需锁定目标 WPS 发行版并完成 publish 验证。

2. **能否直接复用现有 Absorb Web UI？**  
   **不能直接复用扩展 sidepanel**（硬依赖 `chrome.*`）。桌面 Vue 也不是问答 UI。  
   **P0 采用轻量独立页**；中期抽取无扩展依赖的 UI/net 核后再收敛。

3. **选区 / 全文读取程度？**  
   - Task Pane + COM 已实测：普通正文/选区可用；表格 Text 含 `\u0007`；OpenXML 约 Text 的 300× 且含 Heading/Table。  
   - 页眉脚注/文本框/图片仍声明限制。

4. **OpenXML 是否值得作结构化入口？**  
   **值得作为 P1 结构增强原料，不建议 P0 直接喂模型。** 体积显著大于 Text；需专用转换（标题/表/图），不能假设「有 XML = 有 Markdown」。

5. **事件机制能否支撑上下文感知？**  
   **机制上可以**：`WindowSelectionChange` + `WindowActivate` 等齐全；网页关闭自动反注册。  
   产品上必须：**只更新本地上下文，禁止自动 LLM**（防 R7/R12）。

6. **通信机制？**  
   - 加载项内：**PluginStorage**（官方明确；PoC 采用）  
   - 到 Absorb：**本机 HTTP 桥**（与扩展同源）  
   - `postMessage`：不预设；未证前不依赖  

7. **是否需要单独 WPS Adapter？**  
   **需要。** 采集与 chrome 扩展完全不同；Adapter 映射到统一 `InvocationInput`。

8. **是否改后端 API / Context Builder？**  
   **跑通最小闭环：可不改。**  
   正式体验建议：`DocType` 增加 wps/docx、prompt 来源文案、工具裁剪；仍走 `/api/ask`。

9. **目标网络安装升级是否可行？**  
   **文档层可行（publish.xml）**；本预研**未完成**正式 publish 与内网实测 → 条件项。

10. **当前最大技术风险？**  
    (1) 目标版本/生产 publish（R1/R10）  
    (2) 前端 UI 统一成本（R9）  
    (3) 正文质量与大文档（R4–R6）  
    (4) 多文档串线未压测（R8）  

11. **正式 MVP 应含？**  
    Ribbon + Task Pane + 选区解释 + 全文理解 + session 追问 + scope 隔离 + publish 安装；知识关联可做弱入口。详见 `implementation-roadmap.md`。

12. **是否值得投入正式开发？**  
    **值得在前置条件满足后投入 MVP**（CONDITIONAL GO）。若目标客户仅 Mac、或无法使用加载项/企业发布通道，则应 NO GO。

---

## 验收项 A1–A12（当前）

| 编号 | 状态 |
|---|---|
| A1 安装 | **通过**（`wpsjs debug` + publish.xml + isload） |
| A2 Ribbon | **通过**（截图 Absorb PoC） |
| A3 Task Pane | **通过**（人工截图确认轻量侧栏） |
| A4 前端页 | 轻量页 **通过**；完整 Absorb UI **否**（预期） |
| A5 选区 | **通过**（COM + Task Pane 可读文档上下文） |
| A6 全文 | **通过**（Task Pane `pageMdPreview` + COM OpenXML） |
| A7 事件 | **通过**（侧栏显示「停止选区监听」= 监听已开） |
| A8 页面通信 | Task Pane 内直调 API **已通**；Ribbon→Pane PluginStorage 仍建议再点「解释选区」确认 |
| A9 后端 | **通过**（`cli.port=55478`，WPS 形态 payload SSE 应答，见 `ask-poc-result.md`） |
| A10 隔离 | 契约有；**未多窗口实测** |
| A11 部署 | debug 注册 **通过**；生产 publish **未做** |
| A12 安全 | 代码路径符合主动发送；**待人工确认** |

## 转为 GO 的前置条件

1. ~~人工确认 Task Pane + 选区事件~~ **已完成**  
2. ~~`/health` + `/api/ask`~~ **HTTP 契约已完成**；建议再在 Task Pane 填端口点一次按钮做 UI 闭环  
3. 至少一次生产向 `wpsjs publish` 安装/卸载（目标发行版）（A11）  
4. 产品确认接受「轻量侧栏先行 / 完整 UI 后置」  

若生产发行版无法 publish 或目标客户环境禁止 localhost → 维持 CONDITIONAL / 视情况 NO GO。
