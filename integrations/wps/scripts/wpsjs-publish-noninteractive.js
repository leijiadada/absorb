/**
 * 非交互 wpsjs 在线发布：绕过 inquirer。
 * 用法：node scripts/wpsjs-publish-noninteractive.js http://127.0.0.1:3901/
 */
const path = require("path");
const fs = require("fs");

process.chdir(path.resolve(__dirname, ".."));

const wpsjsLib = path.resolve(__dirname, "..", "node_modules", "wpsjs", "src", "lib");
const buildMoudle = require(path.join(wpsjsLib, "build.js"));
const publishFn = require(path.join(wpsjsLib, "publish.js"));

const serverUrl = process.argv[2];
if (!serverUrl || !serverUrl.endsWith("/")) {
  console.error("需要以 / 结尾的 serverUrl，例如 http://127.0.0.1:3901/");
  process.exit(1);
}

(async () => {
  await buildMoudle.buildWithArgs({ pluginType: "online" });
  const buildRoot = path.resolve(process.cwd(), "wps-addon-build");
  const ribbon = path.join(buildRoot, "ribbon.xml");
  if (!fs.existsSync(ribbon)) {
    console.error("缺少 wps-addon-build/ribbon.xml");
    process.exit(1);
  }
  await publishFn({ serverUrl });
  setTimeout(() => process.exit(0), 500);
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
