// Turns one Alertmanager webhook notification into one event per alert. A
// re-delivered notification repeats each alert's source event id, and a resolve
// carries the link key of the firing it ends, so a firing alert sent again is a
// duplicate and a new firing after a resolve is a new event.

interface Alert {
  status: string;
  fingerprint: string;
  startsAt: string;
  endsAt?: string;
  labels?: Record<string, string>;
  annotations?: Record<string, string>;
  generatorURL?: string;
}

interface Notification {
  version: string;
  receiver?: string;
  groupKey?: string;
  alerts: Alert[];
}

const WEBHOOK_VERSION = "4";

// Alertmanager writes an alert that has no end as the zero time.
function instant(value: string | undefined): string {
  if (!value || value.startsWith("0001-01-01")) return "";
  const t = new Date(value);
  if (isNaN(t.getTime())) throw new Error("not a time: " + value);
  return t.toISOString();
}

function intake(req: { payload: string }) {
  let msg: Notification;
  try {
    msg = JSON.parse(req.payload);
  } catch (e) {
    throw new Error("not an Alertmanager notification");
  }
  if (!msg || !Array.isArray(msg.alerts)) throw new Error("notification carries no alerts");
  if (msg.version !== WEBHOOK_VERSION) throw new Error(`webhook version ${msg.version}, want ${WEBHOOK_VERSION}`);
  return msg.alerts.map((a, i) => {
    const start = instant(a.startsAt);
    if (!a.fingerprint || !start) throw new Error(`alert ${i} has no fingerprint or start time`);
    if (a.status !== "firing" && a.status !== "resolved") throw new Error(`alert ${i} has status ${a.status}`);
    const end = instant(a.endsAt);
    const fields: Record<string, unknown> = {
      status: a.status,
      alertname: (a.labels || {}).alertname || "",
      fingerprint: a.fingerprint,
      labels: a.labels || {},
      annotations: a.annotations || {},
      starts_at: start,
      receiver: msg.receiver || "",
      group_key: msg.groupKey || "",
    };
    if (end) fields.ends_at = end;
    if (a.generatorURL) fields.generator_url = a.generatorURL;
    return {
      type: "alert",
      source_event_id: `${a.fingerprint}:${start}:${a.status}`,
      link_key: `${a.fingerprint}:${start}`,
      occurred_at: a.status === "resolved" && end ? end : start,
      fields,
    };
  });
}

// The package defines no operation, so core never calls run.
function run() {
  throw new Error("alertmanager has no operations");
}
