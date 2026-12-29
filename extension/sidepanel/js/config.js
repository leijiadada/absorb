// Absorb 阅读助手 - 常量配置
export const STORAGE_KEY = 'absorb-state';
export const SETTINGS_KEY = 'absorb-settings';
export const DRAFT_KEY = 'absorb-draft';   // 输入框草稿（关面板不丢）
// 文档卡状态表：url → {state, documentId, charCount, ...}；仅持久化终态（ready/error），
// reading 为内存态（面板关闭即中断）
export const DOCCARDS_KEY = 'absorb-doccards';
// 桌面端下载落地页：指向 releases 页避免在扩展内写死版本号
export const DESKTOP_DOWNLOAD_URL = 'https://github.com/leijiadada/absorb/releases';
