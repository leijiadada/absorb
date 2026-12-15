/**
 * 模拟内网静态托管：wps-addon-build 在根路径，publish.html 在 /installer/
 */
const path = require("path");
const express = require("express");

const root = path.resolve(__dirname, "..");
const port = Number(process.argv[2] || 3901);
const app = express();
app.use((req, res, next) => {
  res.setHeader("Access-Control-Allow-Origin", "*");
  next();
});
const addonRoot = ["wps-addon-build", "dist"]
  .map((d) => path.join(root, d))
  .find((d) => {
    try {
      return require("fs").existsSync(path.join(d, "ribbon.xml"));
    } catch {
      return false;
    }
  });
if (!addonRoot) {
  console.error("missing wps-addon-build/ or dist/ with ribbon.xml; run npm run build");
  process.exit(1);
}
app.use("/", express.static(addonRoot));
app.use("/installer", express.static(path.join(root, "wps-addon-publish")));
app.get("/health", (_req, res) => res.send("ok"));
app.listen(port, "127.0.0.1", () => {
  console.log(`publish static http://127.0.0.1:${port}/ (ribbon.xml / installer/publish.html)`);
});
