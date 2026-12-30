import { createServer } from "node:http";
import { readFile } from "node:fs/promises";
const port = Number(process.env.PGBASE_EXAMPLE_PORT ?? 5173);
const routes = new Map([
  ["/", [new URL("./index.html", import.meta.url), "text/html"]],
  ["/app.js", [new URL("./app.js", import.meta.url), "text/javascript"]],
]);
// Keep a closed allowlist: only the browser SDK's built runtime modules are
// exposed. server.test.mjs traverses imports to detect missing dependencies.
const browserModules = [
  "admin", "auth-cookie", "auth-protocol", "auth-scope", "auth-store",
  "files", "index", "realtime", "records", "request-options", "response",
  "session-rotation", "sse", "state-storage", "transport", "types",
];
for (const name of browserModules) {
  const file = new URL(`../../sdk/typescript/dist/${name}.js`, import.meta.url);
  routes.set(`/sdk/${name}.js`, [file, "text/javascript"]);
}
const server = createServer(async (request, response) => {
  const route = routes.get(request.url);
  if (request.method !== "GET" || !route) {
    response.writeHead(404).end();
    return;
  }
  const [file, type] = route;
  try {
    const content = await readFile(file);
    response.writeHead(200, { "Content-Type": type, "Cache-Control": "no-store" });
    response.end(content);
  } catch {
    response.writeHead(503).end("Build the local SDK first.");
  }
});
server.listen(port, "127.0.0.1", () => {
  const address = server.address();
  console.log(`Notes example: http://127.0.0.1:${typeof address === "object" && address !== null ? address.port : port}`);
});
