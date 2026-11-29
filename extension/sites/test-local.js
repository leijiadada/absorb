// 本地表单页测试配方（不计入产品配方清单）。
self.siteRecipes = self.siteRecipes || {};
self.siteRecipes['test-local'] = {
  id: 'test-local',
  match: { hosts: ['localhost', '127.0.0.1'] },
  fields: [
    { key: 'title', label: '标题', type: 'input', selectors: ['#title', 'input[name="title"]'] },
    { key: 'content', label: '正文', type: 'richtext', selectors: ['#content', 'textarea[name="content"]'] }
  ],
  // 发布按钮由用户亲手点击；此声明仅用于 form-tools 的禁触护栏。
  submit: { selector: '#submit', text: '发布' },
  success: { urlIncludes: '/posted' },
  safety: { confirmBeforeSubmit: true, denyFieldPatterns: ['password', 'captcha', 'otp'] }
};
