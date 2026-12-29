// Absorb 阅读助手 - 国际化文案
// 职责：集中管理 sidepanel 全部面向用户文案，按浏览器语言切换中英文。
// manifest 元数据与右键菜单 title 走宿主原生 i18n 机制（_locales/ 目录），
// 与此处的 key 分开维护，命名尽量对齐。加语言：新增语言表对象并接入 selectTable。

const zh = {
  // 错误提示（异常态）
  errors: {
    desktopNotReady: '桌面端未就绪\n\n请先启动 Absorb 桌面端程序，再重新提问。',
    desktopMissing: '尚未安装 Absorb 桌面端\n\n请先下载安装桌面端程序，再重新提问。',
    serviceNotRunning: '助手服务未启动\n\n请先启动本机的 Absorb 助手程序，再重新提问。',
    connectionTimeout: '连接超时\n\n助手服务响应过慢，请稍后重试。',
    serverError: '助手服务出错了\n\n请稍后重试，若持续出现请重启助手程序。',
    requestRejected: '请求无法处理\n\n请检查输入后重试，若持续出现请重启助手程序。',
    agentError: '助手服务返回了错误\n\n请稍后重试，若持续出现请重启助手程序。',
    unknown: '发生未知错误，请稍后重试。',
    streamBroken: '网络中断，回答不完整',
    testConnFailed: '无法连接，请检查服务是否启动',
    testConnError: '服务返回异常（{status}）',
    screenshotUnsupported: '当前页面不支持截图，请改用上传或粘贴图片。',
    screenshotFailed: '截图失败，请重试或改用上传图片。',
  },
  // 个人知识关联卡片
  knowledge: {
    sourceOpen: '当前文章 · 打开原文',
    assocTitle: '与你之前的理解有关（{n}）',
    assocYouThink: '你认为：',
    assocYouSaved: '此前记录：',
    assocCompare: '比较新旧理解',
    assocComparePrompt: '这篇内容与我之前对「{title}」的理解有什么不同？',
  },
  // 按稳定错误码查表（服务端 errs.Code），前端据此渲染本地化文案
  errorsByCode: {
    'model.image_unsupported': '当前模型不支持图片输入，请删除图片后重试，或切换到支持视觉的模型',
    'model.auth_invalid': 'API 密钥无效或未授权，请检查密钥',
    'model.rate_limited': '请求过于频繁或额度受限，请稍后重试',
    'model.quota_exceeded': '账户额度不足，请充值后重试',
    'model.context_too_long': '内容超出模型上下文长度上限',
    'model.not_found': '模型不存在，请检查模型配置',
    'model.permission_denied': '无权限访问该模型或接口，请检查模型配置或套餐',
    'model.content_policy': '请求或回答被内容安全策略拦截',
    'model.bad_request': '请求格式有误，请检查输入后重试',
    'model.timeout': '请求超时，请稍后重试',
    'model.network': '无法连接服务，请检查网络与代理设置',
    'model.unavailable': '服务暂不可用，请稍后重试',
    'agent.internal': '服务内部错误，请稍后重试',
  },
  // 过程提示（进行态与完成态）
  process: {
    thinking: '思考中…',
    thinkingFor: '思考中… {sec}s',
    thinkingDone: '思考过程',
    thinkingDoneSec: '思考过程（{sec}s）',
    stepsDone: '已思考并查阅 {count} 步（{sec}s）',
    stepsDoneNoSec: '已思考并查阅 {count} 步',
    stepThinking: '思考',
    stepInterrupted: '已中断',
    testing: '测试中…',
  },
  // ask_user 提问卡片（官方 HITL：模型提问即终止本轮，回答经 /api/ask/answer 续答；
  // 逐题向导：单题呈现、前进/回退、末题统一提交，kind=confirm 为发布确认形态）
  ask: {
    placeholder: '输入你的回答…',
    questionN: '第 {n} 题',
    confirmTitle: '发布确认',
    cardTitle: 'Absorb 想确认一些信息',
    modifyHint: '可随时返回修改',
    progressLabel: '问题进度',
    requiredBadge: '必答',
    prev: '上一题',
    next: '下一题',
    submitAnswer: '提交回答',
    skipHint: '可留空跳过，提交时记为未回答',
    chainLimit: '连环提问已达上限，请直接输入新消息继续',
  },
  // 可视化解释
  visual: {
    generating: '可视化页面生成中…',
    degraded: '可视化页面渲染失败，以下为原始内容',
  },
  // 软提示（建议性）
  soft: {
    roundsWarn: '已 {rounds} 轮对话，建议新建会话以节省 token（历史会话保留在列表中）',
  },
  // 占位提示
  placeholders: {
    inputWithQuote: '针对引用提问，例如：这句话什么意思？',
    inputNoQuote: '右键划词后，针对引用提问',
  },
  // 空态
  empty: {
    historyEmpty: '暂无历史对话',
    sessionEmpty: '（空对话）',
  },
  // 桌面端未安装引导卡片（desktop-guide.js 渲染于空态区）
  desktopGuide: {
    title: '需要 Absorb 桌面端',
    desc: '未检测到桌面端（可能未安装，或正在升级/更新）。插件负责划词与提问，AI 回答由本机桌面端完成。',
    download: '下载桌面端',
    recheck: '我已安装，重新检测',
    checking: '检测中…',
  },
  // 文档卡（PDF 解读：未读取/读取中/已就绪/失败四态）
  doccard: {
    label: '当前文档',
    badgeIdle: '尚未读取',
    badgeReading: '正在读取',
    badgeReady: '已就绪',
    badgeNeedAuth: '需要登录',
    badgeTooLarge: '文件过大',
    badgeNoText: '扫描件 / 无文本层',
    badgeOcrRunning: 'OCR 识别中',
    badgeOcrDownloading: '下载组件中',
    badgeEncrypted: '已加密',
    badgeInvalidUrl: '链接无效',
    badgeError: '读取失败',
    metaSource: 'PDF 文档 · 当前浏览器标签页',
    descIdle: '读取文档正文后，Absorb 才能基于整份文档进行解读和追问。',
    read: '读取文档',
    retry: '重试',
    step1: '正在检查 PDF 来源',
    step2: '正在下载文档',
    step3: '正在提取正文',
    processing: '正在处理文档，请稍候……',
    metaReady: '正文已提取 · {chars} 字 · 文本层可读取',
    metaPartial: '正文部分提取 · {chars} 字',
    suggestTitle: '从理解这份文档开始',
    reread: '重新读取',
    errorGeneric: '读取失败，请稍后重试。',
    errorTimeout: '读取超时，请检查网络后重试。',
    // 扫描件 OCR 交互文案
    scanDesc: '该 PDF 未包含可读文本层（可能是扫描件），可通过本地离线 OCR 按页识别正文。',
    scanDescPages: '该 PDF 共 {total} 页，未包含可读文本层（扫描件），可选择页范围进行本地离线 OCR 识别。',
    ocrRangeLabel: '页范围',
    ocrRangePlaceholder: '如 1-20 或 10-50',
    ocrRangeHint: '按 PDF 顶栏物理页码填写，扫完后将自动在后台补全整本。',
    ocrRunRange: '开始识别',
    ocrRunJump: '优先识别',
    ocrMorePages: '优先识别其他页',
    ocrResumePages: '继续识别剩余页',
    ocrCancel: '取消',
    ocrPause: '暂停',
    ocrBgRunning: '后台补扫中 · 已完成 {done}/{total} 页',
    ocrBgBadge: '补扫 {done}/{total}',
    ocrPaused: '已暂停后台识别（已识别页已保留，可继续提问或随时续扫）。',
    ocrNeedDownloadHint: '首次使用将按组件清单下载本地离线 OCR 组件，不消耗模型 Token。',
    ocrDiagramHint: '本地离线 OCR 适合正文检索与问答；复杂图表、公式或代码框建议直接用侧栏截图提问。',
    ocrDownloading: '正在下载本地 OCR 组件… {pct}%',
    ocrInstalling: '正在校验并安装本地 OCR 组件…',
    ocrPhaseProbing: '正在检查扫描件页面信息…',
    ocrPhaseRendering: '正在渲染第 {page} 页…',
    ocrPhaseRunning: '正在离线识别第 {done}/{total} 页…',
    ocrPhaseIndexing: '识别完成，正在构建检索索引…',
    ocrEta: '预计剩余约 {sec} 秒',
    ocrCanceled: '已取消 OCR 识别（已完成页已缓存，下次可继续）。',
    ocrStage_status: '检查 OCR 组件状态失败',
    ocrTaskFailed: 'OCR 任务执行失败',
    ocrStage_install: '启动 OCR 组件安装失败',
    ocrStage_submit: '提交 OCR 识别任务失败',
    ocrStage_submit_response: '读取 OCR 提交结果失败，任务可能已经创建',
    ocrStage_cancel: '取消 OCR 任务失败',
    ocrStage_cancel_install: '取消 OCR 组件安装失败',
    ocrStage_progress_connect: '任务已提交，连接 OCR 进度流失败',
    ocrStage_progress_read: '任务已提交，读取 OCR 进度流中断',
    ocrStage_progress_poll: '恢复 OCR 任务进度失败',
    ocrConnectionFailed: '无法连接桌面端或连接已中断，请确认桌面端运行后重试。',
    ocrNotInstalled: '本地 OCR 组件尚未安装。',
    ocrStatusError: '获取本地 OCR 组件状态失败。',
    ocrInstallError: '下载本地 OCR 组件失败，请检查网络或代理后重试。',
  },
  // 本地文件访问引导卡：扩展拿不到本地文件地址且未授权时显示
  fileaccess: {
    title: '需要开启本地文件访问',
    desc: '读取本地 PDF 需要授权扩展访问文件网址。当前无法获取本地文件地址。',
    btn: '去设置',
    hint: '打开「允许访问文件网址」开关后回到此面板，会自动继续。',
  },
  // 网页建议 chips：普通网页空态区，从 pageMd 标题组句
  webchips: {
    title: '你可能想了解',
    question: '文中〈{title}〉这部分讲了什么？',
  },
  // 文档工具栏
  docbar: {
    chars: '{chars} 字',
    expand: '展开文档信息',
    collapse: '收起',
    hide: '隐藏本文档工具栏',
    restore: '恢复文档工具栏',
    infoTitle: '文档信息',
    rowName: '文件名称',
    rowChars: '正文提取',
    rowPages: '已识别页',
    rowStatus: '内容状态',
    pagesCoverage: '第 {pages} 页（共 {total} 页）',
    pagesAll: '全部 {total} 页',
    statusReady: '已提取',
    statusPartial: '部分提取（完整性以解析结果为准）',
  },
  // 按钮文案
  buttons: {
    ask: '发送',
    stop: '停止',
    stopped: '⏹ 已停止',
    retry: '重试',
    reconnect: '重连',
    newSession: '新会话',
    continue: '继续',
    scrollBottom: '回到底部',
  },
  // 代码块复制
  copy: {
    copy: '复制',
    copyMsg: '复制全文',
    copied: '✓ 已复制',
  },
  // 图表全屏查看器
  lightbox: {
    zoomIn: '放大（滚轮）',
    zoomOut: '缩小（滚轮）',
    reset: '重置视图（适配窗口）',
    close: '关闭（Esc / 点击空白）',
    downsampled: '历史缩略图（原图不保留，点击放大查看）',
    originalNotKept: '原图不保留，可重新截图核对',
  },
  // 图卡片工具栏（复制/下载/新窗口三键）
  fig: {
    copy: '复制图片',
    download: '下载 PNG',
    open: '新窗口打开',
    copyFailed: '图片复制失败，请改用下载',
    exportFailed: '图片导出失败，请重试',
  },
  // HTML 静态文案（sidepanel.html 经 data-i18n* 属性替换）
  ui: {
    docTitle: 'Absorb 阅读助手',
    historyTip: '查看历史',
    remoteLoadFailed: '加载失败，请确认桌面端已启动',
    newTip: '新对话',
    historyTitle: '历史对话',
    emptyTitle: '从阅读开始，深入理解',
    emptyTip1: '围绕当前网页提问，探索内容背后的观点与知识。',
    removeChip: '移除该标签',
    webSource: '网页',
    me: '我',
    imageTip: '插入图片',
    imageDisabledTip: '当前模型不支持图片输入',
    imageMenuTitle: '选择图片来源',
    imageRegion: '区域截图',
    imageElement: '元素截图',
    imageViewport: '视口截图',
    imageUpload: '上传图片',
    imagePaste: '粘贴图片',
    imageRemove: '移除图片',
    imageCompressing: '处理中…',
    pageImagesAttached: '已附带 {n} 张页面配图',
    imageCropHint: '拖拽选择区域，或按 Esc 取消',
    pasteImageDegraded: '无法确认图片在文中的位置，已按粘贴顺序放到末尾。',
    imageRefLabel: '图片',
    refOpenLink: '打开链接',
    imageRefLost: '图片需重新粘贴',
  },
  wps: {
    selectionPlaceholder: '选中文字后，点击「Absorb → 解释选区」',
    understandFullPrompt: '请理解这篇文档的核心内容',
    busyTip: '当前有回答正在生成或提交中，请稍后再试',
    fullDocumentFailed: '无法读取当前文档，请确认文档仍处于打开状态后重试',
    cancelUnconfirmed: '已停止本地生成，但后端取消尚未确认',
  },
};

const en = {
  errors: {
    desktopNotReady: 'Desktop not ready\n\nStart the Absorb desktop app, then ask again.',
    desktopMissing: 'Absorb desktop app is not installed\n\nDownload and install the desktop app first, then ask again.',
    serviceNotRunning: 'The assistant service is not running\n\nStart the local Absorb assistant, then ask again.',
    connectionTimeout: 'Connection timed out\n\nThe assistant service is slow to respond. Please try again later.',
    serverError: 'The assistant service returned an error\n\nPlease try again later. If it persists, restart the assistant.',
    requestRejected: 'The request cannot be processed\n\nCheck your input and try again.',
    agentError: 'The assistant service reported an error\n\nPlease try again later. If it persists, restart the assistant.',
    unknown: 'An unknown error occurred. Please try again later.',
    streamBroken: 'Network interrupted — the answer is incomplete',
    testConnFailed: 'Cannot connect. Check that the service is running',
    testConnError: 'The service returned an error ({status})',
    screenshotUnsupported: 'Screenshots are not supported on this page. Use upload or paste instead.',
    screenshotFailed: 'Screenshot failed. Retry, or use upload instead.',
  },
  knowledge: {
    sourceOpen: 'current article · open original',
    assocTitle: 'Related to your past understanding ({n})',
    assocYouThink: 'You noted: ',
    assocYouSaved: 'Previously noted: ',
    assocCompare: 'Compare past & new',
    assocComparePrompt: 'How does this differ from my past understanding of "{title}"?',
  },
  errorsByCode: {
    'model.image_unsupported': 'The current model does not support image input. Remove the image and retry, or switch to a vision-capable model.',
    'model.auth_invalid': 'API key is invalid or unauthorized. Check your key.',
    'model.rate_limited': 'Too many requests or quota exceeded. Try again later.',
    'model.quota_exceeded': 'Account quota exceeded. Top up and retry.',
    'model.context_too_long': 'Content exceeds the model context length limit.',
    'model.not_found': 'Model not found. Check your model configuration.',
    'model.permission_denied': 'No permission for this model or API. Check model config or plan.',
    'model.content_policy': 'Request or response blocked by content policy.',
    'model.bad_request': 'Bad request. Check your input and retry.',
    'model.timeout': 'Request timed out. Try again later.',
    'model.network': 'Cannot connect to the service. Check network and proxy settings.',
    'model.unavailable': 'Service temporarily unavailable. Try again later.',
    'agent.internal': 'Internal server error. Try again later.',
  },
  process: {
    thinking: 'Thinking…',
    thinkingFor: 'Thinking… {sec}s',
    thinkingDone: 'Thought process',
    thinkingDoneSec: 'Thought process ({sec}s)',
    stepsDone: 'Thought & checked {count} steps ({sec}s)',
    stepsDoneNoSec: 'Thought & checked {count} steps',
    stepThinking: 'Thinking',
    stepInterrupted: 'Interrupted',
    testing: 'Testing…',
  },
  ask: {
    placeholder: 'Type your answer…',
    questionN: 'Question {n}',
    confirmTitle: 'Publish confirmation',
    cardTitle: 'Absorb needs a few confirmations',
    modifyHint: 'Go back anytime to edit',
    progressLabel: 'Progress',
    requiredBadge: 'Required',
    prev: 'Previous',
    next: 'Next',
    submitAnswer: 'Submit answer',
    skipHint: 'Leave blank to skip — recorded as unanswered',
    chainLimit: 'Too many follow-up questions. Type a new message to continue',
  },
  visual: {
    generating: 'Rendering visual explanation…',
    degraded: 'Visual rendering failed, showing raw content below',
  },
  soft: {
    roundsWarn: '{rounds} rounds in this conversation. Start a new one to save tokens (history stays in the list)',
  },
  placeholders: {
    inputWithQuote: 'Ask about the quoted text, e.g. What does this sentence mean?',
    inputNoQuote: 'Select text on a page, then right-click to ask',
  },
  empty: {
    historyEmpty: 'No history yet',
    sessionEmpty: '(empty conversation)',
  },
  // Desktop-not-installed guide card (rendered by desktop-guide.js in the empty state)
  desktopGuide: {
    title: 'Absorb desktop app required',
    desc: 'Desktop app not detected (not installed, or being upgraded). The extension handles selection and asking; AI answers run in the local desktop app.',
    download: 'Download desktop app',
    recheck: 'Already installed? Re-check',
    checking: 'Checking…',
  },
  // Document card (PDF reading: idle / reading / ready / error states)
  doccard: {
    label: 'Current document',
    badgeIdle: 'Not read yet',
    badgeReading: 'Reading',
    badgeReady: 'Ready',
    badgeNeedAuth: 'Sign-in required',
    badgeTooLarge: 'File too large',
    badgeNoText: 'Scanned / No text',
    badgeOcrRunning: 'Running OCR',
    badgeOcrDownloading: 'Downloading OCR',
    badgeEncrypted: 'Encrypted',
    badgeInvalidUrl: 'Invalid URL',
    badgeError: 'Read failed',
    metaSource: 'PDF document · current browser tab',
    descIdle: 'Absorb needs the document text before it can interpret and follow up on the full document.',
    read: 'Read document',
    retry: 'Retry',
    step1: 'Checking PDF source',
    step2: 'Downloading document',
    step3: 'Extracting text',
    processing: 'Processing the document, please wait…',
    metaReady: 'Text extracted · {chars} chars · text layer readable',
    metaPartial: 'Text partially extracted · {chars} chars',
    suggestTitle: 'Start by understanding this document',
    reread: 'Read again',
    errorGeneric: 'Read failed. Please try again later.',
    errorTimeout: 'Read timed out. Check your network and retry.',
    scanDesc: 'This PDF has no readable text layer (likely a scan). You can extract pages using local offline OCR.',
    scanDescPages: 'This {total}-page PDF has no text layer (scanned). Choose a page range to run local offline OCR.',
    ocrRangeLabel: 'Pages',
    ocrRangePlaceholder: 'e.g. 1-20 or 10-50',
    ocrRangeHint: 'Use the PDF viewer page numbers; remaining pages continue in the background automatically.',
    ocrRunRange: 'Start OCR',
    ocrRunJump: 'Prioritize OCR',
    ocrMorePages: 'Prioritize other pages',
    ocrResumePages: 'Resume remaining pages',
    ocrCancel: 'Cancel',
    ocrPause: 'Pause',
    ocrBgRunning: 'Scanning remaining pages · {done}/{total}',
    ocrBgBadge: 'OCR {done}/{total}',
    ocrPaused: 'Background OCR paused (recognized pages are kept and ready for Q&A).',
    ocrNeedDownloadHint: 'First-time use downloads the offline OCR component specified in the manifest (no LLM tokens used).',
    ocrDiagramHint: 'Offline OCR is best for prose and search; use sidebar screenshots for complex diagrams, formulas, or code.',
    ocrDownloading: 'Downloading local OCR component… {pct}%',
    ocrInstalling: 'Verifying and installing OCR component…',
    ocrPhaseProbing: 'Inspecting scanned PDF pages…',
    ocrPhaseRendering: 'Rendering page {page}…',
    ocrPhaseRunning: 'Running offline OCR ({done}/{total} pages)…',
    ocrPhaseIndexing: 'OCR complete, building search index…',
    ocrEta: '~{sec}s remaining',
    ocrCanceled: 'OCR canceled (completed pages were cached for next time).',
    ocrStage_status: 'Failed to check the OCR component',
    ocrTaskFailed: 'OCR task execution failed',
    ocrStage_install: 'Failed to start OCR component installation',
    ocrStage_submit: 'Failed to submit the OCR task',
    ocrStage_submit_response: 'Failed to read the OCR submission response; the task may have been created',
    ocrStage_cancel: 'Failed to cancel the OCR task',
    ocrStage_cancel_install: 'Failed to cancel OCR component installation',
    ocrStage_progress_connect: 'Task submitted, but the OCR progress stream could not connect',
    ocrStage_progress_read: 'Task submitted, but reading the OCR progress stream was interrupted',
    ocrStage_progress_poll: 'Failed to recover OCR task progress',
    ocrConnectionFailed: 'The desktop app could not be reached or the connection was interrupted. Check that it is running and retry.',
    ocrNotInstalled: 'Local OCR component is not installed.',
    ocrStatusError: 'Failed to check local OCR component status.',
    ocrInstallError: 'Failed to download local OCR component. Check network/proxy and retry.',
  },
  // Local file access guide card: shown when the extension cannot obtain
  // the local file address and access is not granted yet
  fileaccess: {
    title: 'Local file access required',
    desc: 'Reading local PDFs requires granting the extension access to file URLs. The local file address is currently unavailable.',
    btn: 'Open settings',
    hint: 'Turn on "Allow access to file URLs", then come back to this panel to continue automatically.',
  },
  // Web suggestion chips: empty-state on plain pages, composed from pageMd headings
  webchips: {
    title: 'You may want to know',
    question: 'What does the section "{title}" cover?',
  },
  // Document toolbar
  docbar: {
    chars: '{chars} chars',
    expand: 'Expand document info',
    collapse: 'Collapse',
    hide: 'Hide this document toolbar',
    restore: 'Restore document toolbar',
    infoTitle: 'Document info',
    rowName: 'File name',
    rowChars: 'Text extracted',
    rowPages: 'OCR pages',
    rowStatus: 'Content status',
    pagesCoverage: 'Pages {pages} of {total}',
    pagesAll: 'All {total} pages',
    statusReady: 'Extracted',
    statusPartial: 'Partially extracted (completeness depends on parsing)',
  },
  buttons: {
    ask: 'Send',
    stop: 'Stop',
    stopped: '⏹ Stopped',
    retry: 'Retry',
    reconnect: 'Reconnect',
    newSession: 'New session',
    continue: 'Continue',
    scrollBottom: 'Scroll to bottom',
  },
  copy: {
    copy: 'Copy',
    copyMsg: 'Copy response',
    copied: '✓ Copied',
  },
  lightbox: {
    zoomIn: 'Zoom in (scroll)',
    zoomOut: 'Zoom out (scroll)',
    reset: 'Reset view (fit to window)',
    close: 'Close (Esc / click outside)',
    downsampled: 'Historical thumbnail (original not kept, click to enlarge)',
    originalNotKept: 'Original image is not kept. Take a new screenshot if needed.',
  },
  // Figure card toolbar (copy / download / open-in-tab)
  fig: {
    copy: 'Copy image',
    download: 'Download PNG',
    open: 'Open in new tab',
    copyFailed: 'Copy failed. Try download instead.',
    exportFailed: 'Export failed. Try again.',
  },
  ui: {
    docTitle: 'Absorb Reading Assistant',
    historyTip: 'View history',
    remoteLoadFailed: 'Load failed. Make sure the desktop app is running',
    newTip: 'New conversation',
    historyTitle: 'History',
    emptyTitle: 'Start reading, go deeper',
    emptyTip1: 'Ask about the current page to explore the ideas and knowledge behind the content.',
    removeChip: 'Remove chip',
    webSource: 'Web',
    me: 'Me',
    imageTip: 'Insert image',
    imageDisabledTip: 'The current model does not support image input',
    imageMenuTitle: 'Choose image source',
    imageRegion: 'Region screenshot',
    imageElement: 'Element screenshot',
    imageViewport: 'Viewport screenshot',
    imageUpload: 'Upload image',
    imagePaste: 'Paste image',
    imageRemove: 'Remove image',
    imageCompressing: 'Processing…',
    pageImagesAttached: 'Attached {n} page image(s)',
    imageCropHint: 'Drag to select an area, or press Esc to cancel',
    pasteImageDegraded: "Couldn't match image positions; added at the end in paste order.",
    imageRefLabel: 'image',
    refOpenLink: 'Open link',
    imageRefLost: 'Image needs re-pasting',
  },
  wps: {
    selectionPlaceholder: 'Select text, then choose Absorb → Explain Selection',
    understandFullPrompt: 'Please explain the core content of this document.',
    busyTip: 'An answer is being generated or submitted. Please try again later.',
    fullDocumentFailed: 'Unable to read the current document. Make sure it is still open and retry.',
    cancelUnconfirmed: 'Stopped locally, but the backend cancellation is not confirmed yet',
  },
};

let uiLang = 'zh-CN';
let messages = zh;

export function initI18n(lang) {
  if (typeof lang === 'string' && lang.trim()) {
    uiLang = lang;
    messages = /^zh/i.test(uiLang) ? zh : en;
  }
  return uiLang;
}

export { messages, uiLang };

// 按服务端稳定错误码返回本地化文案；未登记时返回 undefined，由调用方回退通用提示。
export function errorByCode(code) {
  return messages.errorsByCode?.[code];
}

// 模板取值：t('errors.serverError') / t('process.thinkingDone', { count: 120 })
export function t(key, params = {}) {
  const msg = key.split('.').reduce((o, k) => o?.[k], messages);
  if (typeof msg !== 'string') return key;
  return msg.replace(/\{(\w+)\}/g, (_, k) => params[k] ?? '');
}

// 把 HTML 静态文案按当前语言替换（浏览器不会替换 HTML 里的 __MSG_*__，只能 JS 注入）：
// data-i18n → textContent；data-i18n-placeholder → 写回 data-placeholder
// （contenteditable 占位由 CSS attr(data-placeholder) 渲染）；
// data-i18n-tip → 写回 data-tip（自定义 CSS 气泡文案）；
// data-i18n-aria → aria-label（图标按钮的无障碍名）
export function applyDomI18n(root = document) {
  document.documentElement.lang = uiLang;
  root.querySelectorAll('[data-i18n]').forEach((el) => {
    el.textContent = t(el.dataset.i18n);
  });
  root.querySelectorAll('[data-i18n-placeholder]').forEach((el) => {
    el.dataset.placeholder = t(el.dataset.i18nPlaceholder);
  });
  root.querySelectorAll('[data-i18n-tip]').forEach((el) => {
    el.dataset.tip = t(el.dataset.i18nTip);
  });
  root.querySelectorAll('[data-i18n-aria]').forEach((el) => {
    el.setAttribute('aria-label', t(el.dataset.i18nAria));
  });
  root.querySelectorAll('[data-i18n-title]').forEach((el) => {
    const v = t(el.dataset.i18nTitle);
    el.title = v;
    if (el.getAttribute('aria-label')) el.setAttribute('aria-label', v);
  });
}
