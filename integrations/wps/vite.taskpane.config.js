import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { defineConfig } from 'vite';

const here = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(here, '..', '..');
const extSidepanel = path.join(repoRoot, 'extension', 'sidepanel');
const extIcons = path.join(repoRoot, 'extension', 'icons');

function copyFile(src, dest) {
  fs.mkdirSync(path.dirname(dest), { recursive: true });
  fs.copyFileSync(src, dest);
}

const SIDEPANEL_VENDOR_FILES = [
  'highlight.github.min.css',
  'marked.min.js',
  'purify.min.js',
  'highlight.min.js'
];

function packTaskpanePlugin() {
  return {
    name: 'wps-taskpane-pack',
    closeBundle() {
      const dist = path.join(here, 'dist');
      const distUi = path.join(dist, 'ui');
      fs.mkdirSync(distUi, { recursive: true });

      copyFile(path.join(extSidepanel, 'sidepanel.css'), path.join(dist, 'sidepanel', 'sidepanel.css'));
      copyFile(
        path.join(extSidepanel, 'js', 'visual', 'visual.css'),
        path.join(dist, 'sidepanel', 'js', 'visual', 'visual.css')
      );
      for (const name of SIDEPANEL_VENDOR_FILES) {
        copyFile(
          path.join(extSidepanel, 'vendor', name),
          path.join(dist, 'sidepanel', 'vendor', name)
        );
      }
      copyFile(path.join(extIcons, 'Artwork.png'), path.join(dist, 'icons', 'Artwork.png'));

      let html = fs.readFileSync(path.join(extSidepanel, 'sidepanel.html'), 'utf8');
      html = html.replace('<head>', '<head>\n  <base href="../sidepanel/" />');
      html = html.replace(/\s*<script type="module" src="js\/main\.js"><\/script>/, '');

      const scripts = [
        '../js/util.js',
        '../js/document/reader.js',
        '../js/bridge/context.js',
        '../js/bridge/auth.js',
        '../js/bridge/port-discovery.js',
        '../js/host/lifecycle.js',
        '../assets/taskpane.js'
      ];
      const injected = scripts.map((src) => `  <script src="${src}"></script>`).join('\n');
      html = html.replace('</body>', `${injected}\n</body>`);
      fs.writeFileSync(path.join(distUi, 'taskpane.html'), html);
    }
  };
}

export default defineConfig({
  root: here,
  base: './',
  plugins: [packTaskpanePlugin()],
  build: {
    outDir: path.join(here, 'dist'),
    emptyOutDir: false,
    lib: {
      entry: path.resolve(here, 'taskpane', 'entry.js'),
      name: 'AbsorbWpsTaskpane',
      formats: ['iife'],
      fileName: () => 'assets/taskpane.js'
    },
    rollupOptions: {
      output: {
        inlineDynamicImports: true
      }
    }
  }
});
