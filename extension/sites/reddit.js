// Reddit 文字帖配方（按 2026-11-29 真实登录页 DOM 校准）。
// 注意：标题 / 社区按钮 / 发帖按钮都在 open shadow root 里，执行器用 Runtime.evaluate 穿透。
self.siteRecipes = self.siteRecipes || {};
self.siteRecipes['reddit-text-post'] = {
  id: 'reddit-text-post',
  version: 5,
  match: { hosts: ['reddit.com', 'www.reddit.com', 'old.reddit.com'] },
  fields: [
    {
      key: 'subreddit',
      label: '目标版块',
      type: 'communityPicker',
      hostSelector: 'community-picker#post-submit-community-picker',
      selectors: [
        'rpl-dialog-trigger button',
        'button.button-bordered',
        'button'
      ],
      dialogSelector: '#post-submit-community-picker-dialog',
      inputSelectors: ['textarea[placeholder="搜索"]'],
      resultSelectors: ['li', '[role="option"]', 'button']
    },
    {
      key: 'title',
      label: '标题',
      type: 'input',
      selectors: [
        'post-composer-title[name="title"] textarea[name="title"]',
        'textarea[aria-label="标题"]',
        'textarea[placeholder="标题"]'
      ]
    },
    {
      key: 'content',
      label: '正文',
      type: 'richtext',
      selectors: [
        'shreddit-composer[name="body"] div[aria-label="帖子正文字段"]',
        'shreddit-composer[name="body"] div[contenteditable="true"]',
        'div[role="textbox"][contenteditable="true"]'
      ]
    },
    {
      key: 'flair',
      label: 'Flair',
      type: 'flairPicker',
      optional: true,
      selectors: [
        'button#reddit-post-flair-button',
        'r-post-flairs-modal[name="flair"] button'
      ]
    }
  ],
  // 方向约定：发布/保存草稿按钮由用户在网页上亲手点击；选择器仅用于
  // form-tools 的禁触护栏（click 命令命中即拒绝），agent 侧无任何发布动作。
  submit: {
    selector: 'button#inner-post-submit-button',
    selectors: [
      'button#inner-post-submit-button',
      'r-post-form-submit-button#submit-post-button button'
    ],
    text: '发帖'
  },
  saveDraft: {
    selector: 'button#inner-save-draft-button',
    selectors: ['button#inner-save-draft-button']
  },
  success: { urlIncludes: '/comments/' },
  safety: { confirmBeforeSubmit: true, denyFieldPatterns: ['password', 'captcha', 'otp', '2fa'] }
};
