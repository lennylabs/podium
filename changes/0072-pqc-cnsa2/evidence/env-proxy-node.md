# Evidence: Node's environment-proxy mode on Node 22, 24, and 26

The validation that `steps.md` owes for 0072.S9: whether the TypeScript SDK's detection of Node's environment-proxy mode matches the behavior of Node 24 and Node 26, beside Node 22, where it was first checked. Run on 2026-12-08 with Node 22.22.0, 24.15.0, and 26.14.0 on macOS (arm64).

## Method

A parent process starts a plain-HTTP proxy that records each request it receives and answers 502, and a target server. For each trigger and each setting of the proxy variables, it starts a child Node process that makes one request with `node:http`, `node:https`, and the global `fetch`, to `http://podium-target.test:<port>/x` and `https://podium-target.test:<port>/x`. The host name does not resolve, so a request that the child sends directly fails with `ENOTFOUND`, and a request that reaches the proxy is recorded there. The script is reproduced at the end of this file.

## Result

The three Node releases route the same requests through the proxy. In the table, *proxy* means the proxy recorded the request and *direct* means it did not.

| Trigger | Variables | `node:http` | `node:https` | `fetch` http | `fetch` https |
|:--|:--|:--|:--|:--|:--|
| none | `HTTP_PROXY` and `HTTPS_PROXY` | direct | direct | direct | direct |
| none | `http_proxy` and `https_proxy` | direct | direct | direct | direct |
| none | uppercase to the proxy, lowercase to a closed port | direct | direct | direct | direct |
| none | `HTTP_PROXY` alone | direct | direct | direct | direct |
| `NODE_USE_ENV_PROXY=1` | `HTTP_PROXY` and `HTTPS_PROXY` | proxy | proxy | proxy | proxy |
| `NODE_USE_ENV_PROXY=1` | `http_proxy` and `https_proxy` | proxy | proxy | proxy | proxy |
| `NODE_USE_ENV_PROXY=1` | uppercase to the proxy, lowercase to a closed port | lowercase proxy, connection refused | lowercase proxy, connection refused | lowercase proxy, connection refused | lowercase proxy, connection refused |
| `NODE_USE_ENV_PROXY=1` | `HTTP_PROXY` alone | proxy | direct | proxy | proxy |
| `--use-env-proxy` argument | `HTTP_PROXY` and `HTTPS_PROXY` | proxy | proxy | proxy | proxy |
| `--use-env-proxy` argument | `http_proxy` and `https_proxy` | proxy | proxy | proxy | proxy |
| `--use-env-proxy` argument | uppercase to the proxy, lowercase to a closed port | lowercase proxy, connection refused | lowercase proxy, connection refused | lowercase proxy, connection refused | lowercase proxy, connection refused |
| `--use-env-proxy` argument | `HTTP_PROXY` alone | proxy | direct | proxy | proxy |
| `NODE_OPTIONS=--use-env-proxy` | `HTTP_PROXY` and `HTTPS_PROXY` | proxy | proxy | proxy | proxy |
| `NODE_OPTIONS=--use-env-proxy` | `http_proxy` and `https_proxy` | proxy | proxy | proxy | proxy |
| `NODE_OPTIONS=--use-env-proxy` | uppercase to the proxy, lowercase to a closed port | lowercase proxy, connection refused | lowercase proxy, connection refused | lowercase proxy, connection refused | lowercase proxy, connection refused |
| `NODE_OPTIONS=--use-env-proxy` | `HTTP_PROXY` alone | proxy | direct | proxy | proxy |
| `NODE_USE_ENV_PROXY=true` | `HTTP_PROXY` and `HTTPS_PROXY` | direct | direct | direct | direct |
| `NODE_USE_ENV_PROXY=true` | `http_proxy` and `https_proxy` | direct | direct | direct | direct |
| `NODE_USE_ENV_PROXY=true` | uppercase to the proxy, lowercase to a closed port | direct | direct | direct | direct |
| `NODE_USE_ENV_PROXY=true` | `HTTP_PROXY` alone | direct | direct | direct | direct |
| `NODE_USE_ENV_PROXY=0` | `HTTP_PROXY` and `HTTPS_PROXY` | direct | direct | direct | direct |
| `NODE_USE_ENV_PROXY=0` | `http_proxy` and `https_proxy` | direct | direct | direct | direct |
| `NODE_USE_ENV_PROXY=0` | uppercase to the proxy, lowercase to a closed port | direct | direct | direct | direct |
| `NODE_USE_ENV_PROXY=0` | `HTTP_PROXY` alone | direct | direct | direct | direct |

Findings:

- The mode is on exactly when `NODE_USE_ENV_PROXY` is `1`, when `--use-env-proxy` is a Node argument, or when `NODE_OPTIONS` holds `--use-env-proxy`. `NODE_USE_ENV_PROXY=true` and `NODE_USE_ENV_PROXY=0` leave it off. This is the detection rule of §7.6.3, and the SDK implements it in `envProxyOn`.
- While the mode is on, `node:http`, `node:https`, and the global `fetch` all use the proxy, so the SDK's `cnsa2` transport over `node:http` and `node:https` is subject to it, as the rule assumes.
- The lowercase variable wins over the uppercase one for every client.
- With `HTTP_PROXY` alone, `node:https` sends an `https` request directly, and the global `fetch` sends it through `HTTP_PROXY`. Refusing when any of the four variables names an `https://` proxy covers both behaviors.
- The only difference between releases is how `fetch` forwards a plain-HTTP request: Node 22 and 24 open a `CONNECT` tunnel, and Node 26 sends an absolute-form `GET`. It does not change which requests reach the proxy.

## Script

```js
// Environment-proxy check for 0072.S9: which triggers make node:http,
// node:https, and fetch send through the proxy variables, and which
// variable names Node reads.
import http from "node:http";
import net from "node:net";
import { spawn } from "node:child_process";
const run = (args, env) => new Promise((res) => { const c = spawn(process.execPath, args, { env }); let out = ""; c.stdout.on("data", (d) => (out += d)); c.stderr.on("data", (d) => (out += d)); c.on("close", () => res(out)); });

const seen = [];
const proxy = http.createServer((req, res) => { seen.push(`${req.method} ${req.url}`); res.writeHead(502); res.end(); });
proxy.on("connect", (req, sock) => { seen.push(`CONNECT ${req.url}`); sock.on("error", () => {}); sock.end("HTTP/1.1 502 Bad Gateway\r\n\r\n"); });
proxy.on("clientError", (_e, sock) => sock.destroy());
await new Promise((r) => proxy.listen(0, "127.0.0.1", r));
const pport = proxy.address().port;
const target = http.createServer((_q, s) => { s.end("direct"); });
await new Promise((r) => target.listen(0, "127.0.0.1", r));
const tport = target.address().port;

const child = (kind) => `
const kind=${JSON.stringify(kind)};
const httpURL="http://podium-target.test:${tport}/x";
const httpsURL="https://podium-target.test:${tport}/x";
const done=(r)=>{console.log(r);process.exit(0)};
setTimeout(()=>done("timeout"),3000);
if(kind==="fetch-http") fetch(httpURL).then(r=>done("status "+r.status),e=>done("error "+(e.cause?.code||e.message)));
if(kind==="fetch-https") fetch(httpsURL).then(r=>done("status "+r.status),e=>done("error "+(e.cause?.code||e.message)));
if(kind==="http") require("node:http").get(httpURL,r=>done("status "+r.statusCode)).on("error",e=>done("error "+e.code));
if(kind==="https") require("node:https").get(httpsURL,r=>done("status "+r.statusCode)).on("error",e=>done("error "+(e.code||e.message)));
`;
const triggers = {
  none: { env: {}, args: [] },
  NODE_USE_ENV_PROXY: { env: { NODE_USE_ENV_PROXY: "1" }, args: [] },
  execArgv: { env: {}, args: ["--use-env-proxy"] },
  NODE_OPTIONS: { env: { NODE_OPTIONS: "--use-env-proxy" }, args: [] },
  "NODE_USE_ENV_PROXY=true": { env: { NODE_USE_ENV_PROXY: "true" }, args: [] },
  "NODE_USE_ENV_PROXY=0": { env: { NODE_USE_ENV_PROXY: "0" }, args: [] },
};
const vars = { HTTP_PROXY: "upper", http_proxy: "lower" };
const proxyURL = `http://127.0.0.1:${pport}`;
const rows = [];
for (const [tname, t] of Object.entries(triggers)) {
  for (const [vname, vlabel] of Object.entries({ ...vars, both: "both", httponly: "HTTP_PROXY only" })) {
    for (const kind of ["http", "https", "fetch-http", "fetch-https"]) {
      const env = { PATH: process.env.PATH, ...t.env };
      if (vname === "httponly") { env.HTTP_PROXY = proxyURL; }
      else if (vname === "both") { env.HTTP_PROXY = proxyURL; env.HTTPS_PROXY = proxyURL; env.http_proxy = "http://127.0.0.1:1"; env.https_proxy = "http://127.0.0.1:1"; }
      else { env[vname] = proxyURL; env[vname.replace("HTTP", "HTTPS").replace("http_", "https_")] = proxyURL; }
      seen.length = 0;
      const out = await run([...t.args, "-e", child(kind)], env);
      rows.push({ trigger: tname, vars: vlabel, kind, proxied: seen.length > 0 ? seen[0] : "-", result: out.trim().split("\n")[0] });
    }
  }
}
console.log(`node ${process.version}`);
for (const r of rows) console.log([r.trigger, r.vars, r.kind, r.proxied, r.result].join(" | "));
proxy.close(); target.close();
```
