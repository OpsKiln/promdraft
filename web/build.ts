// Builds the web UI into dist/, which the Go program embeds.
import { readdir, rm } from "node:fs/promises";

const dist = `${import.meta.dir}/dist`;
for (const f of await readdir(dist)) if (f !== ".gitkeep") await rm(`${dist}/${f}`, { recursive: true });

const out = await Bun.build({
  entrypoints: [`${import.meta.dir}/src/main.tsx`],
  outdir: dist,
  minify: true,
  target: "browser",
  naming: "app-[hash].[ext]",
  define: { "process.env.NODE_ENV": '"production"' },
});
const name = (end: string) => out.outputs.map((o) => o.path.replaceAll("\\", "/").split("/").pop()!).find((n) => n.endsWith(end));
const page = await Bun.file(`${import.meta.dir}/src/index.html`).text();
await Bun.write(`${dist}/index.html`, page.replace("__CSS__", `/${name(".css")}`).replace("__JS__", `/${name(".js")}`));
await Bun.write(`${dist}/icon.svg`, Bun.file(`${import.meta.dir}/src/icon.svg`));
console.log(out.outputs.map((o) => `${o.path} ${Math.round(o.size / 1024)} kB`).join("\n"));
