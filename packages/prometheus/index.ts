declare function setting(key: string): string | null;
declare function secret(ref: string): string;
declare function fetch(req: { url: string; headers?: Record<string, string> }): {
  status: number;
  body: string;
};

function query(params: Record<string, string>): string {
  return Object.keys(params)
    .filter((k) => params[k] !== undefined && params[k] !== "")
    .map((k) => `${k}=${encodeURIComponent(params[k])}`)
    .join("&");
}

function bearer(): string | null {
  try {
    return secret("bearer_token.token") || null;
  } catch (e) {
    // The token is optional: a server without one has none stored.
    return null;
  }
}

function run(req: { operation: string; input: Record<string, string> }) {
  const base = (setting("url") || "").replace(/\/+$/, "");
  if (!base) throw new Error("the server URL setting is empty");
  let path: string;
  let params: Record<string, string>;
  switch (req.operation) {
    case "query":
      path = "/api/v1/query";
      params = { query: req.input.query, time: req.input.time };
      break;
    case "query_range":
      path = "/api/v1/query_range";
      params = { query: req.input.query, start: req.input.start, end: req.input.end, step: req.input.step };
      break;
    default:
      throw new Error("no operation " + req.operation);
  }
  const headers: Record<string, string> = { Accept: "application/json" };
  const token = bearer();
  if (token) headers.Authorization = "Bearer " + token;
  const res = fetch({ url: `${base}${path}?${query(params)}`, headers });
  let body: { status?: string; data?: unknown; error?: string };
  try {
    body = JSON.parse(res.body);
  } catch (e) {
    throw new Error(`prometheus answered ${res.status} with a body that is not JSON`);
  }
  if (res.status !== 200 || body.status !== "success") {
    throw new Error(`prometheus answered ${res.status}: ${body.error || res.body.slice(0, 200)}`);
  }
  return { output: JSON.stringify(body.data) };
}
