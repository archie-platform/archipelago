declare function setting(key: string): string | null;
declare function dial(host: string, port: number, opts: { protocol: string; user: string; auth: string }): number;
declare const conn: {
  exec(handle: number, command: string): { stdout: string; stderr: string; exit: number };
  close(handle: number): void;
};

interface Target {
  name: string;
  address: string;
  user: string;
  paths: string[];
}

function targets(): Target[] {
  const raw = setting("hosts");
  if (!raw) throw new Error("the hosts setting is empty");
  const list = JSON.parse(raw) as Target[];
  if (!Array.isArray(list)) throw new Error("the hosts setting is a JSON list");
  return list;
}

// normalise resolves "." and ".." so a path can't climb out of its root.
function normalise(path: string): string {
  const out: string[] = [];
  for (const part of path.split("/")) {
    if (part === "" || part === ".") continue;
    if (part === "..") out.pop();
    else out.push(part);
  }
  return "/" + out.join("/");
}

// confine returns the cleaned path when it is absolute, plain and under one of
// the host's configured roots.
function confine(path: string, roots: string[]): string {
  if (!path.startsWith("/")) throw new Error(`path ${path} must be absolute`);
  if (/[\u0000-\u001f\u007f']/.test(path)) throw new Error("path contains a control character or a quote");
  const clean = normalise(path);
  const inside = (roots || []).some((root) => {
    const r = normalise(root);
    return r === "/" ? false : clean === r || clean.startsWith(r + "/");
  });
  if (!inside) throw new Error(`path ${clean} is outside the paths configured for the host`);
  return clean;
}

function command(op: string, input: { path: string; older_than_hours?: number }, path: string): string {
  const q = `'${path}'`;
  switch (op) {
    case "disk_usage":
      return `df -P -B1 -- ${q}`;
    case "dir_sizes":
      return `du -x -B1 -d 1 -- ${q} | sort -rn | head -n 200`;
    case "old_files":
      return `find ${q} -xdev -type f -mmin +${Math.floor(input.older_than_hours! * 60)} -printf '%s %p\\n' | sort -rn | head -n 200`;
    default:
      throw new Error("no operation " + op);
  }
}

function run(req: { operation: string; input: { host: string; path: string; older_than_hours?: number } }) {
  const target = targets().find((t) => t.name === req.input.host);
  if (!target) throw new Error(`host ${req.input.host} is not configured`);
  const path = confine(req.input.path, target.paths);
  const cmd = command(req.operation, req.input, path);
  const at = target.address.lastIndexOf(":");
  const host = at < 0 ? target.address : target.address.slice(0, at);
  const port = at < 0 ? 22 : parseInt(target.address.slice(at + 1), 10);
  const handle = dial(host, port, { protocol: "ssh", user: target.user, auth: "ssh_key.private_key" });
  try {
    const res = conn.exec(handle, cmd);
    if (res.exit !== 0) throw new Error(`command exited ${res.exit}: ${res.stderr.slice(0, 200)}`);
    return { output: res.stdout };
  } finally {
    conn.close(handle);
  }
}
