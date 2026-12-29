import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath, URL } from 'node:url'
import { defineConfig } from 'vite'

const here = path.dirname(fileURLToPath(import.meta.url))

const WPS_FILES = [
    'manifest.xml',
    'main.js',
    'ribbon.xml',
    'images/1.svg',
    'images/2.svg',
    'images/3.svg',
    'images/newFromTemp.svg',
    'js/util.js',
    'js/document/reader.js',
    'js/document/events.js',
    'js/bridge/context.js',
    'js/bridge/auth.js',
    'js/bridge/port-discovery.js',
    'js/host/lifecycle.js',
    'js/ribbon.js',
]

function copyWpsFiles() {
    return {
        name: 'wps-copy-files',
        closeBundle() {
            const dist = path.join(here, 'dist')
            for (const rel of WPS_FILES) {
                const src = path.join(here, rel)
                if (!fs.existsSync(src)) continue
                const dest = path.join(dist, rel)
                fs.mkdirSync(path.dirname(dest), { recursive: true })
                fs.copyFileSync(src, dest)
            }
        }
    }
}

// https://vitejs.dev/config/
export default defineConfig({
    base: './',
    plugins: [copyWpsFiles()],
    resolve: {
        alias: {
            '@': fileURLToPath(new URL('./src', import.meta.url))
        }
    },
    server: {
        host: '0.0.0.0'
    }
})
