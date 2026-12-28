import { useMutation } from "@tanstack/react-query";
import { type FormEvent, type KeyboardEvent, useEffect, useRef, useState } from "react";
import { api, type Run, type TimelineEvent, useEvents, useItem, useTerminal } from "./api";
import { kindLabel, stateLabel, stepOf } from "./ui";

export function ItemPanel({ id, onClose }: { id: number; onClose: () => void }) {
  const { data: item, error } = useItem(id);
  const [model, setModel] = useState("");
  const action = useMutation({ mutationFn: (name: "cancel" | "retry") => (name === "retry" ? api.retry(id, model.trim()) : api.cancel(id)) });
  if (error) return <aside className="panel error">{error.message}</aside>;
  if (!item) return <aside className="panel" />;
  const run = item.run;
  const canCancel = !["done", "failed", "cancelled"].includes(item.state);
  const canRetry = item.state === "failed" || item.state === "cancelled";
  const active = item.state === "running" || item.state === "needs_input";

  return (
    <aside className="panel" aria-label={item.title}>
      <div className="panel-head">
        <div>
          <span className={`badge ${item.state}`}>{stateLabel[item.state]}</span>
          <h2>{item.title}</h2>
          <p className="meta">
            #{item.id} · {item.project} · {item.permission_mode} · {item.model || "default model"}
          </p>
          <p className="meta">
            <a href={`#/tasks/${item.task_id}`}>Task {item.task_id}</a> {stepOf(item)}
          </p>
        </div>
        <div className="actions">
          {canCancel && (
            <button disabled={action.isPending} onClick={() => action.mutate("cancel")}>
              Cancel
            </button>
          )}
          {canRetry && <input aria-label="Model for the retry" placeholder={item.model || "Same model"} size={12} value={model} onChange={(e) => setModel(e.target.value)} />}
          {canRetry && (
            <button className="primary" disabled={action.isPending} onClick={() => action.mutate("retry")}>
              Retry
            </button>
          )}
          <button className="quiet" onClick={onClose} aria-label="Close">
            ×
          </button>
        </div>
      </div>
      {action.error && <p className="error">{action.error.message}</p>}
      {run?.result && item.state === "done" && <p className="summary">{run.result.summary}</p>}
      {run?.error && item.state === "failed" && <p className="summary bad">{run.error}</p>}
      {item.state === "awaiting_approval" && (
        <a className="button primary" href={`#/review/${id}`}>
          Review round {run?.round}
        </a>
      )}
      {run && run.commits !== null && item.state !== "awaiting_approval" && <a href={`#/review/${id}`}>Show the changes</a>}
      {run && item.state === "needs_input" && <ReplyForm id={id} run={run} />}
      {run?.block && <Terminal id={id} active={active} />}
      {item.runs.length > 0 && <Runs runs={item.runs} />}
      <details open={!run}>
        <summary>Prompt</summary>
        <pre className="prompt">{item.prompt}</pre>
      </details>
      <Timeline id={id} />
    </aside>
  );
}

const dialogKeys = [
  ["1", "1"],
  ["2", "2"],
  ["3", "3"],
  ["4", "4"],
  ["up", "↑"],
  ["down", "↓"],
  ["enter", "Enter"],
  ["escape", "Esc"],
] as const;

function ReplyForm({ id, run }: { id: number; run: Run }) {
  const [text, setText] = useState("");
  const reply = useMutation({
    mutationFn: (r: { text: string } | { keys: string[] }) => api.reply(id, r),
    onSuccess: (_, r) => "text" in r && setText(""),
  });
  const kind = run.needs_input_kind ?? "message";
  const send = (e?: FormEvent) => {
    e?.preventDefault();
    if (text.trim() && !reply.isPending) reply.mutate({ text });
  };
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) send();
  };
  return (
    <form className="reply" onSubmit={send}>
      <h3>{kindLabel[kind]}</h3>
      {run.needs_input_detail && <p className="detail">{run.needs_input_detail}</p>}
      {kind !== "message" && (
        <>
          <p className="meta">Press the key of an option in the terminal below:</p>
          <div className="keys">
            {dialogKeys.map(([key, label]) => (
              <button type="button" key={key} disabled={reply.isPending} onClick={() => reply.mutate({ keys: [key] })}>
                {label}
              </button>
            ))}
          </div>
        </>
      )}
      <textarea
        aria-label="Message to the agent"
        rows={3}
        value={text}
        onChange={(e) => setText(e.target.value)}
        onKeyDown={onKeyDown}
        placeholder={kind === "message" ? "Message to the agent" : "Or dismiss the dialog and send a message"}
      />
      {kind === "permission" && <p className="meta">A message refuses the permission request.</p>}
      {reply.error && <p className="error">{reply.error.message}</p>}
      <button className="primary" disabled={reply.isPending || !text.trim()}>
        Send message
      </button>
    </form>
  );
}

function Terminal({ id, active }: { id: number; active: boolean }) {
  const { data, error } = useTerminal(id, true, active);
  const ref = useRef<HTMLPreElement>(null);
  // Long empty areas of a full-screen program have no information.
  const content = data?.content.replace(/\n(\s*\n){3,}/g, "\n\n\n").trimEnd();
  useEffect(() => {
    if (ref.current) ref.current.scrollTop = ref.current.scrollHeight;
  }, [content]);
  return (
    <section>
      <h3>Terminal</h3>
      {error ? <p className="meta">{error.message}</p> : <pre ref={ref} className="terminal" tabIndex={0}>{content}</pre>}
    </section>
  );
}

function Runs({ runs }: { runs: Run[] }) {
  return (
    <section>
      <h3>Runs</h3>
      {runs.map((r) => (
        <dl key={r.id} className="run">
          <dt>Run {r.attempt}</dt>
          <dd>
            {r.state.replace("_", " ")} · round {r.round}
            {r.commits !== null && ` · ${r.commits} ${r.commits === 1 ? "commit" : "commits"}`}
          </dd>
          <dt>Branch</dt>
          <dd>
            <code>{r.branch}</code>
          </dd>
          <dt>Worktree</dt>
          <dd>
            <code>{r.worktree_path}</code>
          </dd>
        </dl>
      ))}
    </section>
  );
}

function describe({ payload }: TimelineEvent): string {
  const { text, keys, summary, error, detail, decision, reason } = payload;
  if (decision) return [`${String(decision).replaceAll("_", " ")}.`, reason, text].filter(Boolean).join(" ");
  if (text) return String(text);
  if (Array.isArray(keys) && keys.length > 0) return `keys: ${keys.join(", ")}`;
  return String(error ?? summary ?? detail ?? "");
}

function Timeline({ id }: { id: number }) {
  const { data: events } = useEvents(id);
  return <EventList events={events} />;
}

export function EventList({ events, label }: { events?: TimelineEvent[]; label?: (e: TimelineEvent) => string }) {
  return (
    <section>
      <h3>Timeline</h3>
      <ol className="timeline">
        {events?.map((e) => (
          <li key={e.id}>
            <time dateTime={e.created_at}>{new Date(e.created_at).toLocaleTimeString()}</time>
            <span>
              {label && <span className="meta">{label(e)} </span>}
              <strong>{e.type.replaceAll("_", " ")}</strong> {describe(e)}
            </span>
          </li>
        ))}
      </ol>
    </section>
  );
}
