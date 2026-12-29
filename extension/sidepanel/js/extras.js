// 入口装配的扩展专属能力钩子；未注册时共享逻辑跳过对应功能。
let currentExtras = {};

export function setAppExtras(extras) {
  currentExtras = extras && typeof extras === 'object' ? extras : {};
}

export function getAppExtras() {
  return currentExtras;
}
